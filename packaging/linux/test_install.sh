#!/bin/sh
# 설치 스크립트를 새 HOME에서 시험한다. 서비스는 켜지 않는다.  쓰는 법: test_install.sh 배포묶음 [Kopia묶음]
set -eu
pkg=$(realpath "$1"); eng=${2:+$(realpath "$2")}
t=$(mktemp -d); trap 'chmod -R u+w "$t"; rm -rf "$t"' EXIT
run() { env -i HOME="$t/home" PATH=/usr/bin:/bin "$@"; }
no() { if run "$@" >"$t/out" 2>&1; then echo "실패해야 하는데 됐다: $*"; cat "$t/out"; exit 1; fi; }
mkdir "$t/home" "$t/x"; tar -xzf "$pkg" -C "$t/x"; d=$(echo "$t"/x/*)
echo 가짜 > "$t/bad.tgz"
no "$d/install.sh" --no-service --engine "$t/bad.tgz"; grep -q 체크섬 "$t/out"
[ ! -e "$t/home/.local/lib/drc" ] || { echo "체크섬이 다른데 무엇인가 깔렸다"; exit 1; }
mkdir -p "$t/home/.local/lib/drc"; echo 남의것 > "$t/home/.local/lib/drc/x"
if [ -n "$eng" ]; then set -- --no-service --engine "$eng"; else set -- --no-service; fi
no "$d/install.sh" "$@"; [ "$(cat "$t/home/.local/lib/drc/x")" = 남의것 ]
rm -r "$t/home/.local/lib/drc"
run "$d/install.sh" "$@"; run "$d/install.sh" "$@" >/dev/null      # 두 번 해도 된다
drc="$t/home/.local/bin/drc"
mkdir -p "$t/자료/안" "$t/디스크"; head -c 300000 /dev/urandom > "$t/자료/안/a"; echo 글 > "$t/자료/b"
run "$drc" add "$t/자료"; run "$drc" keep "$t/디스크/노아"; run "$drc" backup >/dev/null; run "$drc" drill | tee "$t/out"
grep -q '되살려 봤음' "$t/out"
run "$t/home/.local/lib/drc/install.sh" --remove
[ ! -e "$t/home/.local/lib/drc" ] && [ ! -e "$drc" ] && [ -d "$t/home/.local/share/drc" ] && [ -d "$t/디스크/노아" ]
echo "설치 시험: 됨"
