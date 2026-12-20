#!/usr/bin/env python3
"""
Link 随身语音本地推理引擎（GTCRN 神经降噪 + Silero VAD v5 人声门控 + 3D-Speaker ERes2NetV2 旗舰声纹 + SenseVoice 快令粗听 + Edge Neural TTS）
基于开源 k2-fsa/sherpa-onnx 纯 CPU 推理，仅监听 127.0.0.1，供 Go 服务端内部调用。
"""

import asyncio
import collections
import io
import json
import math
import os
import re
import sys
import threading
import time
import wave
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import parse_qs, urlparse

import edge_tts
import numpy as np
import sherpa_onnx

LISTEN_HOST = os.environ.get("VOICE_ENGINE_HOST", "127.0.0.1")
LISTEN_PORT = int(os.environ.get("VOICE_ENGINE_PORT", "4195"))
MODEL_DIR = os.environ.get("VOICE_ENGINE_MODEL_DIR", "/opt/remote-agent-hub/voice-engine/models")
NUM_THREADS = int(os.environ.get("VOICE_ENGINE_THREADS", "2"))
DEFAULT_TTS_VOICE = os.environ.get("VOICE_TTS_VOICE", "zh-CN-XiaoxiaoNeural")
TTS_CACHE_MAX = 128

SPEAKER_MODEL_FILE = os.environ.get(
    "VOICE_SPEAKER_MODEL",
    "3dspeaker_speech_eres2netv2_sv_zh-cn_16k-common.onnx",
)
SPEAKER_MODEL_ID = os.environ.get("VOICE_SPEAKER_MODEL_ID", "3dspeaker_eres2netv2_zh_16k")
SPEAKER_MODEL_PATH = os.path.join(MODEL_DIR, SPEAKER_MODEL_FILE)
DENOISER_MODEL_PATH = os.path.join(MODEL_DIR, "gtcrn_simple.onnx")
VAD_MODEL_PATH = os.path.join(MODEL_DIR, "silero_vad_v5.onnx")
SENSEVOICE_DIR = os.path.join(
    MODEL_DIR, "sherpa-onnx-sense-voice-zh-en-ja-ko-yue-2024-07-17"
)

TAG_PATTERN = re.compile(r"<\|[^|>]+\|>")


def decode_audio_to_16k_float(raw_bytes: bytes, content_type: str = "") -> tuple[np.ndarray, int]:
    """解析 WAV 或 16kHz 16-bit 单声道 PCM 为归一化 float32 数组。"""
    if not raw_bytes or len(raw_bytes) < 64:
        raise ValueError("音频数据为空或过短")

    if raw_bytes[:4] == b"RIFF" and raw_bytes[8:12] == b"WAVE":
        with wave.open(io.BytesIO(raw_bytes), "rb") as wf:
            channels = wf.getnchannels()
            sampwidth = wf.getsampwidth()
            sample_rate = wf.getframerate()
            frames = wf.readframes(wf.getnframes())
        if sampwidth != 2:
            raise ValueError(f"暂仅支持 16-bit PCM WAV，当前采样位宽={sampwidth * 8}bit")
        pcm = np.frombuffer(frames, dtype=np.int16).astype(np.float32) / 32768.0
        if channels > 1:
            pcm = pcm.reshape(-1, channels).mean(axis=1)
    elif "pcm" in content_type.lower() or "octet-stream" in content_type.lower():
        sample_rate = 16000
        if len(raw_bytes) % 2 == 1:
            raw_bytes = raw_bytes[:-1]
        pcm = np.frombuffer(raw_bytes, dtype=np.int16).astype(np.float32) / 32768.0
    else:
        raise ValueError("仅支持 16-bit WAV 或 16kHz 单声道 PCM 音频")

    if sample_rate != 16000:
        target_len = max(1, int(round(len(pcm) * 16000.0 / float(sample_rate))))
        x_old = np.linspace(0.0, 1.0, num=len(pcm), endpoint=False)
        x_new = np.linspace(0.0, 1.0, num=target_len, endpoint=False)
        pcm = np.interp(x_new, x_old, pcm).astype(np.float32)
        sample_rate = 16000

    return pcm, sample_rate


class VoiceEngine:
    def __init__(self) -> None:
        self._lock = threading.Lock()
        self._tts_lock = threading.Lock()
        self._tts_cache: collections.OrderedDict[tuple[str, str, str], bytes] = collections.OrderedDict()
        self.speaker_extractor = None
        self.recognizer = None
        self.denoiser = None
        self.vad = None
        self.speaker_dim = 0
        self.speaker_model_id = SPEAKER_MODEL_ID
        self.speaker_error = ""
        self.stt_error = ""
        self.denoiser_error = ""
        self.vad_error = ""
        self._load_models()

    def synthesize_tts(self, text: str, voice: str = "", rate_float: float = 1.25) -> tuple[bytes, bool]:
        clean = (text or "").strip()
        if not clean:
            raise ValueError("播报文本不能为空")
        if len(clean) > 360:
            clean = clean[:360]
        v = (voice or DEFAULT_TTS_VOICE).strip() or DEFAULT_TTS_VOICE
        # 将 0.8~1.6 的语速倍率 1:1 映射为 Edge TTS 百分比参数（1.25 -> +25%）
        pct = int(round((max(0.8, min(1.6, float(rate_float))) - 1.0) * 100))
        rate_str = f"+{pct}%" if pct >= 0 else f"{pct}%"
        cache_key = (clean, v, rate_str)
        with self._tts_lock:
            cached = self._tts_cache.get(cache_key)
            if cached is not None:
                self._tts_cache.move_to_end(cache_key)
                return cached, True

        async def _run() -> bytes:
            comm = edge_tts.Communicate(clean, voice=v, rate=rate_str)
            buf = bytearray()
            async for chunk in comm.stream():
                if chunk.get("type") == "audio":
                    buf.extend(chunk["data"])
            return bytes(buf)

        audio = asyncio.run(asyncio.wait_for(_run(), timeout=12.0))
        if not audio:
            raise RuntimeError("神经语音合成未返回音频流")
        with self._tts_lock:
            self._tts_cache[cache_key] = audio
            if len(self._tts_cache) > TTS_CACHE_MAX:
                self._tts_cache.popitem(last=False)
        return audio, False

    def _load_models(self) -> None:
        if os.path.isfile(DENOISER_MODEL_PATH):
            try:
                dcfg = sherpa_onnx.OfflineSpeechDenoiserConfig(
                    model=sherpa_onnx.OfflineSpeechDenoiserModelConfig(
                        gtcrn=sherpa_onnx.OfflineSpeechDenoiserGtcrnModelConfig(
                            model=DENOISER_MODEL_PATH
                        ),
                        num_threads=NUM_THREADS,
                        provider="cpu",
                    )
                )
                self.denoiser = sherpa_onnx.OfflineSpeechDenoiser(dcfg)
                print(f"[voice-engine] 已加载 GTCRN 神经语音增强模型: {os.path.basename(DENOISER_MODEL_PATH)}", flush=True)
            except Exception as exc:
                self.denoiser_error = f"加载 GTCRN 降噪模型失败: {exc}"
                print(f"[voice-engine] {self.denoiser_error}", file=sys.stderr, flush=True)
        else:
            self.denoiser_error = f"缺少 GTCRN 降噪模型: {DENOISER_MODEL_PATH}"
            print(f"[voice-engine] {self.denoiser_error}", file=sys.stderr, flush=True)

        if os.path.isfile(VAD_MODEL_PATH):
            try:
                vcfg = sherpa_onnx.VadModelConfig()
                vcfg.silero_vad.model = VAD_MODEL_PATH
                vcfg.silero_vad.threshold = 0.45
                vcfg.silero_vad.min_silence_duration = 0.35
                vcfg.silero_vad.min_speech_duration = 0.20
                vcfg.silero_vad.window_size = 512
                vcfg.sample_rate = 16000
                vcfg.num_threads = 1
                self.vad = sherpa_onnx.VoiceActivityDetector(vcfg, buffer_size_in_seconds=35)
                print(f"[voice-engine] 已加载 Silero VAD v5 人声门控模型: {os.path.basename(VAD_MODEL_PATH)}", flush=True)
            except Exception as exc:
                self.vad_error = f"加载 Silero VAD v5 失败: {exc}"
                print(f"[voice-engine] {self.vad_error}", file=sys.stderr, flush=True)
        else:
            self.vad_error = f"缺少 Silero VAD v5 模型: {VAD_MODEL_PATH}"
            print(f"[voice-engine] {self.vad_error}", file=sys.stderr, flush=True)

        if os.path.isfile(SPEAKER_MODEL_PATH):
            try:
                cfg = sherpa_onnx.SpeakerEmbeddingExtractorConfig(
                    model=SPEAKER_MODEL_PATH,
                    num_threads=NUM_THREADS,
                    debug=False,
                    provider="cpu",
                )
                if not cfg.validate():
                    raise RuntimeError("声纹模型配置校验失败")
                self.speaker_extractor = sherpa_onnx.SpeakerEmbeddingExtractor(cfg)
                self.speaker_dim = int(self.speaker_extractor.dim)
                print(
                    f"[voice-engine] 已加载旗舰 3D-Speaker 声纹模型 {SPEAKER_MODEL_FILE} ({self.speaker_model_id}, dim={self.speaker_dim})",
                    flush=True,
                )
            except Exception as exc:
                self.speaker_error = f"加载声纹模型失败: {exc}"
                print(f"[voice-engine] {self.speaker_error}", file=sys.stderr, flush=True)
        else:
            self.speaker_error = f"缺少声纹模型文件: {SPEAKER_MODEL_PATH}"
            print(f"[voice-engine] {self.speaker_error}", file=sys.stderr, flush=True)

        sv_model = os.path.join(SENSEVOICE_DIR, "model.int8.onnx")
        if not os.path.isfile(sv_model):
            sv_model = os.path.join(SENSEVOICE_DIR, "model.onnx")
        sv_tokens = os.path.join(SENSEVOICE_DIR, "tokens.txt")
        if os.path.isfile(sv_model) and os.path.isfile(sv_tokens):
            try:
                self.recognizer = sherpa_onnx.OfflineRecognizer.from_sense_voice(
                    model=sv_model,
                    tokens=sv_tokens,
                    num_threads=NUM_THREADS,
                    use_itn=True,
                    language="auto",
                    provider="cpu",
                )
                print(f"[voice-engine] 已加载 SenseVoice 离线语音识别模型: {os.path.basename(sv_model)}", flush=True)
            except Exception as exc:
                self.stt_error = f"加载 SenseVoice 模型失败: {exc}"
                print(f"[voice-engine] {self.stt_error}", file=sys.stderr, flush=True)
        else:
            self.stt_error = f"缺少 SenseVoice 模型目录: {SENSEVOICE_DIR}"
            print(f"[voice-engine] {self.stt_error}", file=sys.stderr, flush=True)

    def _extract_speech_segments_locked(
        self, raw_pcm: np.ndarray, sr: int
    ) -> tuple[np.ndarray, np.ndarray, int]:
        """先经 GTCRN 降噪，再用 Silero VAD v5 精准定位人声区间，返回 (原始无失真人声切片, 降噪纯人声切片, 段落数)。"""
        if self.denoiser is None:
            raise RuntimeError(self.denoiser_error or "GTCRN 降噪模型未就绪")
        if self.vad is None:
            raise RuntimeError(self.vad_error or "Silero VAD v5 模型未就绪")

        den_obj = self.denoiser(raw_pcm, sr)
        den_pcm = np.asarray(den_obj.samples, dtype=np.float32)

        self.vad.reset()
        while not self.vad.empty():
            self.vad.pop()
        win = 512
        segs_raw: list[np.ndarray] = []
        segs_den: list[np.ndarray] = []
        total = len(den_pcm)
        for i in range(0, total, win):
            chunk = den_pcm[i : i + win]
            if len(chunk) < win:
                chunk = np.pad(chunk, (0, win - len(chunk)))
            self.vad.accept_waveform(chunk)
            while not self.vad.empty():
                seg = self.vad.front
                st = int(seg.start)
                samples = np.asarray(seg.samples, dtype=np.float32)
                segs_den.append(samples)
                segs_raw.append(raw_pcm[st : min(len(raw_pcm), st + len(samples))])
                self.vad.pop()
        self.vad.flush()
        while not self.vad.empty():
            seg = self.vad.front
            st = int(seg.start)
            samples = np.asarray(seg.samples, dtype=np.float32)
            segs_den.append(samples)
            segs_raw.append(raw_pcm[st : min(len(raw_pcm), st + len(samples))])
            self.vad.pop()

        raw_voiced = np.concatenate(segs_raw) if segs_raw else np.zeros(0, dtype=np.float32)
        den_voiced = np.concatenate(segs_den) if segs_den else np.zeros(0, dtype=np.float32)
        return raw_voiced, den_voiced, len(segs_den)

    def analyze(self, raw_bytes: bytes, content_type: str, mode: str) -> dict:
        t0 = time.monotonic()
        pcm, sr = decode_audio_to_16k_float(raw_bytes, content_type)
        raw_dur = len(pcm) / float(sr)

        need_embed = mode in ("full", "embed")
        need_stt = mode in ("full", "stt")

        with self._lock:
            raw_voiced, den_voiced, seg_count = self._extract_speech_segments_locked(pcm, sr)
            speech_dur = len(raw_voiced) / float(sr)
            speech_ratio = speech_dur / max(raw_dur, 1e-6)
            rms = math.sqrt(float(np.mean(den_voiced ** 2))) if len(den_voiced) > 0 else 0.0

            result = {
                "ok": True,
                "rawDurationSec": round(raw_dur, 3),
                "durationSec": round(speech_dur, 3),
                "speechDurationSec": round(speech_dur, 3),
                "speechRatio": round(speech_ratio, 3),
                "speechSegments": seg_count,
                "rms": round(rms, 5),
                "speakerDim": self.speaker_dim,
                "speakerModel": self.speaker_model_id,
            }

            # 强硬无真人声门控：经 GTCRN 降噪 + Silero VAD v5 后无有效人声直接拦截，绝不放给大模型
            if speech_dur < 0.35 or rms < 0.0025:
                result["tooQuiet"] = True
                result["noSpeech"] = True
                result["text"] = ""
                result["embedding"] = []
                result["elapsedMs"] = int((time.monotonic() - t0) * 1000)
                print(
                    f"[voice-engine] analyze NO_SPEECH raw={raw_dur:.2f}s speech={speech_dur:.2f}s rms={rms:.5f} {result['elapsedMs']}ms",
                    flush=True,
                )
                return result

            if need_embed:
                if self.speaker_extractor is None:
                    raise RuntimeError(self.speaker_error or "声纹模型未就绪")
                # 使用 Silero VAD 精准切出的原始无失真人声段提 ERes2NetV2 声纹（实测抗噪分离度最优）
                stream = self.speaker_extractor.create_stream()
                stream.accept_waveform(sample_rate=sr, waveform=raw_voiced.tolist())
                stream.input_finished()
                if not self.speaker_extractor.is_ready(stream):
                    raise RuntimeError("有效语音太短，无法提取稳定声纹特征")
                emb = np.array(self.speaker_extractor.compute(stream), dtype=np.float32)
                norm = float(np.linalg.norm(emb))
                if norm > 1e-8:
                    emb = emb / norm
                result["embedding"] = [round(float(v), 6) for v in emb.tolist()]

            if need_stt:
                if self.recognizer is None:
                    raise RuntimeError(self.stt_error or "语音识别模型未就绪")
                # 使用 GTCRN 降噪后的纯净人声段做快令粗听，显著提升嘈杂环境识别率
                s = self.recognizer.create_stream()
                s.accept_waveform(sr, den_voiced)
                self.recognizer.decode_stream(s)
                raw_text = (s.result.text or "").strip()
                clean_text = TAG_PATTERN.sub("", raw_text).strip()
                result["text"] = clean_text

        result["elapsedMs"] = int((time.monotonic() - t0) * 1000)
        print(
            f"[voice-engine] analyze mode={mode} raw={raw_dur:.2f}s speech={speech_dur:.2f}s({seg_count}seg) rms={result['rms']} {result['elapsedMs']}ms",
            flush=True,
        )
        return result


ENGINE = VoiceEngine()


class VoiceHandler(BaseHTTPRequestHandler):
    def log_message(self, fmt: str, *args) -> None:
        return

    def _send_json(self, code: int, payload: dict) -> None:
        body = json.dumps(payload, ensure_ascii=False).encode("utf-8")
        try:
            self.send_response(code)
            self.send_header("Content-Type", "application/json; charset=utf-8")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
        except (BrokenPipeError, ConnectionResetError):
            print(f"[voice-engine] 客户端已提前断开连接，跳过响应写回 (HTTP {code})", flush=True)

    def do_GET(self) -> None:
        parsed = urlparse(self.path)
        if parsed.path == "/health":
            self._send_json(
                200,
                {
                    "ok": ENGINE.speaker_extractor is not None and ENGINE.vad is not None and ENGINE.denoiser is not None,
                    "speakerReady": ENGINE.speaker_extractor is not None,
                    "speakerDim": ENGINE.speaker_dim,
                    "speakerModel": ENGINE.speaker_model_id,
                    "speakerError": ENGINE.speaker_error,
                    "vadReady": ENGINE.vad is not None,
                    "vadError": ENGINE.vad_error,
                    "denoiserReady": ENGINE.denoiser is not None,
                    "denoiserError": ENGINE.denoiser_error,
                    "sttReady": ENGINE.recognizer is not None,
                    "sttError": ENGINE.stt_error,
                    "ttsReady": True,
                    "ttsVoice": DEFAULT_TTS_VOICE,
                },
            )
            return
        self._send_json(404, {"ok": False, "error": "not found"})

    def do_POST(self) -> None:
        parsed = urlparse(self.path)
        if parsed.path == "/tts":
            try:
                length = int(self.headers.get("Content-Length", "0"))
                if length <= 0 or length > 64 * 1024:
                    self._send_json(400, {"ok": False, "error": "TTS 请求体不合法"})
                    return
                payload = json.loads(self.rfile.read(length).decode("utf-8"))
                text = str(payload.get("text") or "").strip()
                voice = str(payload.get("voice") or "").strip()
                rate = float(payload.get("rate") or 1.25)
                audio, hit = ENGINE.synthesize_tts(text, voice=voice, rate_float=rate)
                self.send_response(200)
                self.send_header("Content-Type", "audio/mpeg")
                self.send_header("Content-Length", str(len(audio)))
                self.send_header("X-TTS-Cache", "hit" if hit else "miss")
                self.end_headers()
                self.wfile.write(audio)
            except (BrokenPipeError, ConnectionResetError):
                print("[voice-engine] TTS 客户端已提前断开连接", flush=True)
            except Exception as exc:
                self._send_json(502, {"ok": False, "error": str(exc)})
            return
        if parsed.path != "/analyze":
            self._send_json(404, {"ok": False, "error": "not found"})
            return
        try:
            length = int(self.headers.get("Content-Length", "0"))
            if length <= 0 or length > 16 * 1024 * 1024:
                self._send_json(400, {"ok": False, "error": "音频体积不合法（需小于 16MB）"})
                return
            raw = self.rfile.read(length)
            qs = parse_qs(parsed.query)
            mode = (qs.get("mode") or ["full"])[0].strip().lower()
            if mode not in ("full", "embed", "stt"):
                mode = "full"
            res = ENGINE.analyze(raw, self.headers.get("Content-Type", ""), mode)
            self._send_json(200, res)
        except (BrokenPipeError, ConnectionResetError):
            print("[voice-engine] analyze 客户端已提前断开连接", flush=True)
        except Exception as exc:
            self._send_json(500, {"ok": False, "error": str(exc)})


def _warmup_models() -> None:
    """启动时用 1 秒合成语音预热全部 ONNX 权重与运行时缓冲区，避免首呼冷页缺页抖动。"""
    try:
        sr = 16000
        t = np.arange(sr, dtype=np.float32) / float(sr)
        sig = (0.2 * np.sin(2.0 * math.pi * 220.0 * t) + 0.1 * np.sin(2.0 * math.pi * 660.0 * t)).astype(np.float32)
        pcm16 = np.clip(sig * 32767.0, -32767, 32767).astype(np.int16).tobytes()
        t0 = time.monotonic()
        ENGINE.analyze(pcm16, "application/octet-stream", "full")
        print(f"[voice-engine] 启动预热完成 ({int((time.monotonic() - t0) * 1000)}ms)", flush=True)
    except Exception as exc:
        print(f"[voice-engine] 启动预热跳过: {exc}", file=sys.stderr, flush=True)


def main() -> None:
    _warmup_models()
    server = ThreadingHTTPServer((LISTEN_HOST, LISTEN_PORT), VoiceHandler)
    print(f"[voice-engine] 监听 http://{LISTEN_HOST}:{LISTEN_PORT}", flush=True)
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        pass
    finally:
        server.server_close()


if __name__ == "__main__":
    main()
