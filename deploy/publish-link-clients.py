#!/usr/bin/env python3
"""发布已验收的私有安装包，默认只检查。暂存目录和更新目录须在同一文件系统。"""

import argparse
import fcntl
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import time
import zipfile


FILES = {"android": "Link.apk", "windows": "Link-Windows.zip", "macos": "Link-macOS.zip"}


def digest(path):
    h = hashlib.sha256()
    with path.open("rb") as stream:
        for block in iter(lambda: stream.read(1 << 20), b""):
            h.update(block)
    return h.hexdigest()


def publish(stage, updates, apply):
    manifest = updates / "manifest.json"
    original = manifest.read_bytes()
    entries = json.loads(original)
    release = json.loads((stage / "release.json").read_bytes())
    if set(release) != FILES.keys():
        raise ValueError("三端发行信息不完整")
    planned = []
    for platform, name in FILES.items():
        src, spec = stage / name, release[platform]
        sha, version, build = spec["sha256"], spec["version"], spec["build"]
        if digest(src) != sha:
            raise ValueError(f"{platform} 安装包与验收摘要不同")
        with zipfile.ZipFile(src) as archive:
            if archive.testzip() is not None:
                raise ValueError(f"{platform} 安装包损坏")
        if not re.fullmatch(r"[0-9]+(?:[.][0-9]+)+", version) or not isinstance(build, int):
            raise ValueError(f"{platform} 版本或构建号无效")
        if build <= entries.get(platform, {}).get("build", 0):
            raise ValueError(f"{platform} 构建号未增加")
        rel = f"{platform}/{src.stem}-{version}-{build}{src.suffix}"
        dst = updates / rel
        if dst.exists():
            raise FileExistsError(dst)
        planned.append((src, dst, sha))
        entries[platform] = dict(version=version, build=build, notes=spec["notes"],
                                 file=rel, updatedAt=int(time.time()))
        print(platform, version, build, sha)
    if not apply:
        return
    # 更新中心始终使用完整的旧清单，所有新包复制并再次校验后才原子切换。
    with (stage / "manifest.previous.json").open("xb") as backup:
        backup.write(original)
    for src, dst, sha in planned:
        dst.parent.mkdir(exist_ok=True)
        with dst.open("xb") as out, src.open("rb") as inp:
            shutil.copyfileobj(inp, out)
        if digest(dst) != sha:
            raise ValueError(f"复制校验失败：{dst}")
    ready = stage / "manifest.next.json"
    with ready.open("x", encoding="utf-8") as out:
        json.dump(entries, out, ensure_ascii=False, indent=2)
    if original != manifest.read_bytes():
        raise RuntimeError("清单已被其他操作修改，停止切换")
    os.replace(ready, manifest)
    print("更新中心已切换，上个版本安装包及清单已保留")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("stage", type=Path)
    parser.add_argument("updates", type=Path)
    parser.add_argument("--apply", action="store_true")
    args = parser.parse_args()
    lock = os.open(args.updates, os.O_RDONLY)
    try:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        publish(args.stage, args.updates, args.apply)
    finally:
        os.close(lock)
