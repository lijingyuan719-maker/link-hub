#!/usr/bin/env bash
# 自迭代交付前的离线检查：不访问个人对话、不启动实际模型、不负责上线。
set -euo pipefail
cd "$(dirname "$0")/.."

shasum -a 256 -c android/voice-assets.sha256
python3 -c 'import ast,pathlib,sys
for name in sys.argv[1:]:
    ast.parse(pathlib.Path(name).read_text(), filename=name)' voice-engine/engine.py deploy/publish-link-clients.py

go -C server vet ./... &
vet_pid=$!
go -C server test -race -count=1 -json ./... | python3 -c 'import json,sys
passed=0
for line in sys.stdin:
    event=json.loads(line)
    if event["Action"]=="pass" and "Test" in event and "/" not in event["Test"]:
        passed+=1
    if event["Action"]=="output" and not event.get("Output","").startswith(("=== ","--- PASS:")):
        print(event["Output"],end="")
print("Go 顶层测试通过：",passed)
sys.exit(0 if passed else 1)' &
race_pid=$!
node tests/link-ui.cjs &
ui_pid=$!

failed=0
for job in "$vet_pid" "$race_pid" "$ui_pid"; do
  if ! wait "$job"; then failed=1; fi
done
exit "$failed"
