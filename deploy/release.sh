#!/usr/bin/env bash
# release.sh <sha> — релиз на VPS: releases/<sha>/ → current → restart → health → откат.
# Бинарники должны быть собраны: make build (bin/a-elita-{go,worker,migrate}-<sha>).
set -euo pipefail
SHA=${1:?usage: release.sh <sha>}
HOST=${HOST:-sniper}
APP=/home/ubuntu/crm-go
UNITS=${UNITS:-a-elita-go}

ssh "$HOST" "mkdir -p '$APP/releases/$SHA'"
for b in a-elita-go a-elita-worker a-elita-migrate; do
  [ -f "bin/$b-$SHA" ] || { echo "missing bin/$b-$SHA"; exit 1; }
  rsync -a "bin/$b-$SHA" "$HOST:$APP/releases/$SHA/$b"
  rsync -a config.yaml "$HOST:$APP/releases/$SHA/config.yaml"
done

for u in $UNITS; do
  scp -q "deploy/$u.service" "$HOST:/tmp/$u.service"
  ssh "$HOST" "sudo install -m 644 /tmp/$u.service /etc/systemd/system/$u.service && sudo systemctl daemon-reload && sudo systemctl enable $u >/dev/null 2>&1 || true"
done

PREV=$(ssh "$HOST" "readlink '$APP/current' || true")
ssh "$HOST" "ln -sfn '$APP/releases/$SHA' '$APP/current' && echo '$SHA' > '$APP/DEPLOYED_COMMIT'"

restart_all() {
  for u in $UNITS; do ssh "$HOST" "sudo systemctl restart $u"; done
}

restart_all
if ssh "$HOST" "sleep 1; curl -fsS 127.0.0.1:8139/ready"; then
  echo "released $SHA"
else
  echo "health failed, rolling back to ${PREV:-none}"
  if [ -n "$PREV" ]; then
    ssh "$HOST" "ln -sfn '$PREV' '$APP/current'"
    restart_all
  fi
  exit 1
fi
