#!/bin/sh
# 노아를 내 계정에 설치한다. 관리자(root) 권한을 쓰지 않는다.
#   ./install.sh                설치하고, 로그인하면 일꾼이 켜지게 한다
#   ./install.sh --no-service   설치만 한다
#   ./install.sh --engine 파일  백업 엔진(Kopia) 묶음을 이미 받아 두었을 때. 인터넷을 쓰지 않는다
#   ./install.sh --remove       프로그램을 지운다. 설정과 기록과 사본은 지우지 않는다
set -eu
umask 077
KOPIA=0.23.1
KOPIA_SHA=416d0f84a3dbb321a8b2d8f0997b1a0a6e915babe79ee76fa6e4d2bd1e1c5178
KOPIA_URL="https://github.com/kopia/kopia/releases/download/v$KOPIA/kopia-$KOPIA-linux-x64.tar.gz"
from=$(cd -- "$(dirname -- "$0")" && pwd)
lib="$HOME/.local/lib/drc"
cmd="$HOME/.local/bin/drc"
units="$HOME/.config/systemd/user"
unit="$units/drc.service"
service=yes engine= remove=
die() { echo "안 됐습니다: $*" >&2; exit 1; }
while [ $# -gt 0 ]; do
  case "$1" in
    --no-service) service= ;;
    --engine) [ $# -gt 1 ] || die "--engine 뒤에 파일을 적어 주세요"; engine=$2; shift ;;
    --remove) remove=yes ;;
    *) die "모르는 말입니다: $1" ;;
  esac
  shift
done
[ "$(id -u)" != 0 ] || die "root로 설치하지 않습니다. 자료의 주인 계정으로 하세요"
[ "$(uname -s)-$(uname -m)" = Linux-x86_64 ] || die "이 묶음은 64비트 인텔/AMD 리눅스용입니다"
has_systemd() { command -v systemctl >/dev/null 2>&1 && systemctl --user show-environment >/dev/null 2>&1; }

if [ -n "$remove" ]; then
  if [ -f "$unit" ]; then
    if has_systemd; then systemctl --user disable --now drc.service drc-guard.timer >/dev/null 2>&1 || true; fi
    rm -f -- "$unit" "$units/drc-guard.service" "$units/drc-guard.timer"
    if has_systemd; then systemctl --user daemon-reload || true; fi
  fi
  [ ! -x "$lib/drc" ] || "$lib/drc" stop >/dev/null || true
  # 운영 DB에 만들어 둔 자리(복제 슬롯)를 지운다. 남으면 변경 기록이 쌓인다. 못 지우면 관리자가 칠 명령이 나온다
  if [ -x "$lib/drc-guard" ] && ! "$lib/drc-guard" --release; then echo "위의 명령을 꼭 치세요. 프로그램은 그대로 지웁니다."; fi
  if [ -L "$cmd" ] && [ "$(readlink "$cmd")" = "$lib/drc" ]; then rm -f -- "$cmd"; fi
  [ ! -f "$lib/.drc" ] || rm -rf -- "$lib"
  echo "프로그램을 지웠습니다. 설정과 기록은 $HOME/.local/share/drc 에 그대로 있습니다. 사본도 그대로입니다."
  exit 0
fi

tmp=$(mktemp -d); trap 'rm -rf -- "$tmp"' EXIT
for f in drc drc-fetch drc-drill drc-guard; do [ -f "$from/bin/$f" ] || die "묶음에 $f 이(가) 없습니다. 다시 받아 주세요"; done
if [ -z "$engine" ]; then
  echo "백업 엔진 Kopia $KOPIA 을(를) 공식 배포처에서 받습니다"
  engine="$tmp/kopia.tar.gz"
  if command -v curl >/dev/null 2>&1; then curl -fsSL --proto '=https' --proto-redir '=https' -o "$engine" "$KOPIA_URL" || die "받지 못했습니다: $KOPIA_URL"
  elif command -v wget >/dev/null 2>&1; then wget -q --https-only -O "$engine" "$KOPIA_URL" || die "받지 못했습니다: $KOPIA_URL"
  else die "curl이나 wget이 있어야 합니다. 없으면 $KOPIA_URL 을(를) 받아 --engine 으로 알려 주세요"; fi
fi
[ -f "$engine" ] || die "$engine 이(가) 없습니다"
cp -- "$engine" "$tmp/checked.tar.gz"
got=$(sha256sum "$tmp/checked.tar.gz" | cut -d' ' -f1)
[ "$got" = "$KOPIA_SHA" ] || die "엔진의 체크섬이 다릅니다. 설치하지 않았습니다.
  있어야 할 값: $KOPIA_SHA
  받은 것의 값: $got"
mkdir "$tmp/engine"
tar -xzf "$tmp/checked.tar.gz" -C "$tmp/engine" --strip-components=1 --no-same-owner

[ ! -e "$lib" ] || [ -f "$lib/.drc" ] || die "$lib 에 노아가 아닌 것이 있습니다"
[ ! -e "$cmd" ] || [ -L "$cmd" ] || die "$cmd 에 다른 프로그램이 있습니다"
mkdir -p "$HOME/.local/lib" "$HOME/.local/bin"
running=
if [ -f "$unit" ] && has_systemd && systemctl --user is-active --quiet drc.service; then running=yes; systemctl --user stop drc.service; fi
[ ! -x "$lib/drc" ] || "$lib/drc" stop >/dev/null || true   # 손으로 켠 일꾼이 옛 프로그램으로 남지 않게
new="$lib.new"
rm -rf -- "$new"; mkdir -m 700 "$new" "$new/engine"
touch "$new/.drc"
for f in drc drc-fetch drc-drill drc-guard; do install -m 755 "$from/bin/$f" "$new/$f"; done
install -m 755 "$tmp/engine/kopia" "$new/engine/kopia"
install -m 644 "$tmp/engine/LICENSE" "$new/engine/LICENSE"
for f in LICENSE THIRD_PARTY.md; do install -m 644 "$from/$f" "$new/$f"; done
install -m 755 "$from/install.sh" "$new/install.sh"
rm -rf -- "$lib"; mv -- "$new" "$lib"
ln -sfn "$lib/drc" "$cmd"

if [ -n "$service" ]; then
  if has_systemd; then
    mkdir -p "$(dirname "$unit")"
    cat > "$unit" <<UNIT
[Unit]
Description=Noah backup and restore drills

[Service]
ExecStart=%h/.local/lib/drc/drc agent
Restart=on-failure
RestartSec=30
Nice=10
IOSchedulingClass=idle

[Install]
WantedBy=default.target
UNIT
    # 일꾼이 죽어 있어도 1분마다 DB 디스크를 본다. 지킬 DB가 없으면 켜지지 않는다
    cat > "$units/drc-guard.service" <<UNIT
[Unit]
Description=Noah database disk guard
ConditionPathExists=%h/.local/share/drc/db

[Service]
Type=oneshot
ExecStart=%h/.local/lib/drc/drc-guard
UNIT
    cat > "$units/drc-guard.timer" <<UNIT
[Unit]
Description=Noah database disk guard

[Timer]
OnActiveSec=1min
OnUnitInactiveSec=1min
AccuracySec=5s

[Install]
WantedBy=timers.target
UNIT
    systemctl --user daemon-reload
    systemctl --user enable --now drc-guard.timer >/dev/null 2>&1 || echo "DB 디스크 지킴이를 켜지 못했습니다. systemctl --user status drc-guard.timer 를 보세요"
    systemctl --user enable --now drc.service >/dev/null 2>&1 || die "일꾼을 켜지 못했습니다. systemctl --user status drc 를 보세요"
    echo "일꾼을 켰습니다. 정해 둔 시각에 백업합니다."
    [ "$(loginctl show-user "$(id -un)" -p Linger --value 2>/dev/null)" = yes ] || echo "로그아웃하면 일꾼도 꺼집니다. 늘 켜 두려면 관리자에게 loginctl enable-linger 를 부탁하세요."
  else
    echo "이 컴퓨터에는 사용자 서비스(systemd --user)가 없어 일꾼을 켜지 않았습니다. drc agent 를 켜 두어야 정한 시각에 백업합니다. DB를 지키면 $lib/drc-guard 도 1분마다 켜지게 하세요(cron)."
  fi
elif [ -n "$running" ]; then systemctl --user start drc.service; fi
echo "노아 $("$lib/drc" version) 을(를) 설치했습니다. 이제 drc ui 를 치세요."
case ":$PATH:" in *":$HOME/.local/bin:"*) ;; *) echo "(drc 를 찾지 못하면 $cmd ui 를 치세요)";; esac
