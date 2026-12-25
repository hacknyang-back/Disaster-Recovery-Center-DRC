#!/bin/sh
# 발행 문. git과 sh만 쓴다. Windows에서는 Git에 들어 있는 sh로 돈다.
#   sh memory/gate.sh start          시작: 한 장을 받아 보여 주고, 태그 push에 문을 단다
#   sh memory/gate.sh test 명령…     시험을 돌리고 결과를 LOG.md 맨 위 항목에 적는다
#   sh memory/gate.sh review 바뀐곳|전체 찾은수 남은수 무엇으로     보안 점검을 적는다 (건너뛰면: review 건너뜀 까닭)
#   sh memory/gate.sh check v1.2.3   발행해도 되나. 버전 태그를 push하면 저절로 돈다
WAS=$LC_ALL; export LC_ALL=C
cd "$(git rev-parse --show-toplevel)" || exit 2
unset $(git rev-parse --local-env-vars)   # push 도중에 불려도 다른 저장소를 바르게 본다
LOG=memory/LOG.md
MINE=memory/private

now() { TZ=KST-9 date '+%Y-%m-%d %H:%M'; }
die() { echo "$*" >&2; exit 1; }
note() { mkdir -p $MINE && echo "$(now) | $*" >>$MINE/gate.log; }
card() { [ -s $MINE/card.md ] && echo '한 장 읽음' || echo '한 장 없음'; }
about() { sed -n 's/^제품: *//p' CLAUDE.md | tr -d '\r' | head -n 1 | awk -F ' */ *' -v n="$1" '{print $n}'; }

# 지난 제품들의 기록(비공개)이 이 컴퓨터에 있으면 그 폴더. 없으면 실패하고, 부른 쪽은 그대로 이어 간다.
hkc() {
  for d in "$HKC_DIR" ../hkc ../Knowledge-Center-HKC "$HOME/hkc"; do
    [ -n "$d" ] && [ -f "$d/hkcore/kmap.py" ] && (cd "$d" && pwd) && return
  done
  return 1
}
ask() { # ask 폴더 인자…  →  python -m hkcore 인자…
  k=$1; shift
  for p in python3 python py; do
    "$p" -c 'import sys; sys.exit(sys.version_info < (3, 10))' >/dev/null 2>&1 || continue
    (cd "$k" && PYTHONUTF8=1 "$p" -m hkcore "$@")
    return
  done
  return 1
}

door() { # 태그를 push할 때 check가 돌게 한다
  h=$(git rev-parse --git-path hooks)/pre-push
  if [ ! -e "$h" ]; then
    mkdir -p "${h%/*}"
    printf '#!/bin/sh\n[ -f memory/gate.sh ] || exit 0\nexec sh memory/gate.sh hook\n' >"$h" && chmod +x "$h"
  elif ! grep -q 'memory/gate.sh' "$h"; then
    echo "주의: 다른 pre-push가 이미 있어 문을 달지 못했다. $h 에 'sh memory/gate.sh hook || exit 1'을 넣는다." >&2
  fi
}

start() {
  door
  mkdir -p $MINE && rm -f $MINE/card.md
  if k=$(hkc); then
    GIT_TERMINAL_PROMPT=0 git -C "$k" pull -q --ff-only 2>/dev/null || echo '(기록을 새로 받지 못해 가진 것으로 만든다)'
    ask "$k" map card "$(about 1)" "$(about 2)" "$(about 3)" >$MINE/card.md 2>$MINE/card.err || { rm -f $MINE/card.md; tail -n 1 $MINE/card.err; }
  fi
  note "시작 | $(card)"
  if [ -s $MINE/card.md ]; then cat $MINE/card.md; else echo '한 장 없음: 지난 기록이 이 컴퓨터에 없거나 읽지 못했다. 그대로 일한다.'; fi
}

changed() { git -c core.quotepath=false diff --name-only "$1" "$2" -- . ':(exclude)memory' ':(exclude)*.md'; }   # 코드만 본다

ver() { sed -n 's/^## \(v[0-9][^ ]*\).*/\1/p' $LOG | tr -d '\r' | head -n 1; }   # 맨 위 버전
top() { # 맨 위 버전(v)과 지금 커밋(c). 적으려는 줄의 자리가 있고, 커밋하지 않은 코드가 없어야 한다
  v=$(ver)
  [ -n "$v" ] || die "$LOG 맨 위에 '## v0.1.0 · 날짜' 항목부터 쓴다."
  git rev-parse -q --verify "refs/tags/$v" >/dev/null && die "맨 위 항목 $v 은(는) 이미 태그가 있다. 새 버전 항목부터 쓴다."
  awk -v k="- $1:" '/^## v/ {n++} n == 1 && index($0, k) == 1 {d = 1} END {exit !d}' $LOG || die "$LOG 의 $v 항목에 '- $1:' 줄이 없다."
  dirty=$(git status --porcelain -- . ':(exclude)memory' ':(exclude)*.md' | head -n 3)
  [ -z "$dirty" ] || die "커밋하지 않은 것이 있다. 본 코드와 발행할 코드가 같아야 하니 커밋부터 한다:
$dirty"
  c=$(git rev-parse --short HEAD)
}
put() { # put 이름 글: 맨 위 버전의 그 줄을 새로 쓴다
  LINE="- $1: $2" awk -v k="- $1:" '/^## v/ {n++} n == 1 && !d && index($0, k) == 1 {print ENVIRON["LINE"]; d = 1; next} {print}' $LOG >$LOG.new &&
    cat $LOG.new >$LOG && rm -f $LOG.new
}

runtest() {
  [ $# -gt 0 ] || die '시험 명령을 적는다. 예: sh memory/gate.sh test python -m pytest -q'
  top 시험
  (if [ -n "$WAS" ]; then LC_ALL=$WAS; else unset LC_ALL; fi; exec "$@"); r=$?
  [ $r = 0 ] && w=통과 || w="실패($r)"
  p=${1##*/}; shift; set -- "$p" "$@"   # 프로그램이 놓인 폴더(집 경로)는 적지 않는다
  put 시험 "$w · $c · $* · $(now) · $(card)"
  note "시험 $w | $v | $*"
  echo "$v 시험 $w. $LOG 에 적었다."
  return $r
}

review() { # 무엇을 어떻게 볼지는 정하지 않는다. 했다고 적은 것과, 그 뒤에 코드가 바뀌었는지만 다룬다
  git rev-parse -q --verify "refs/tags/$(ver)" >/dev/null && n=0 || n=1   # 아직 발행하지 않은 맨 위 항목은 뺀다
  p=$(awk -v m=$n '/^## v/ {n++} n > m' $LOG | sed -n -e 's/^- 점검: 전체 · \([0-9a-f]*\) .*/\1/p' -e 's/^- 점검: 바뀐곳 · \([0-9a-f]*\) .*/\1/p' | head -n 1)
  [ -n "$p" ] && from="'git diff $p HEAD'에서 바뀐 곳을 보안 점검해 줘" || from='저장소 전체를 보안 점검해 줘'
  how="sh memory/gate.sh review 바뀐곳|전체 찾은수 남은수 무엇으로   (건너뛰면: review 건너뜀 까닭)
이번에 볼 곳: Claude에게 \"$from\"라고 한다."
  case $1 in
    건너뜀) [ -n "$2" ] || die "까닭을 적는다. $how"
      top 점검; shift
      if [ -z "$p" ]; then x='점검한 적 없음'
      elif x=$(changed "$p" HEAD 2>/dev/null); then x="지난 점검 뒤 바뀐 파일 $(printf '%s' "$x" | grep -c '')개"
      else x='지난 점검 뒤 바뀐 파일 수 모름'; fi
      put 점검 "건너뜀 · $c · $* · $x · $(now)" ;;
    전체 | 바뀐곳) s=$1 f=$2 l=$3
      case $f in '' | *[!0-9]*) die "찾은 수를 적는다. $how" ;; esac
      case $l in '' | *[!0-9]*) die "남은 수를 적는다. $how" ;; esac
      [ -n "$4" ] || die "무엇으로 점검했는지 적는다. $how"
      top 점검; shift 3
      ! awk '/^## v/ {n++} n == 1' $LOG | grep -q '^- 점검: 전체 · ' || s=전체   # 전체를 보고 고친 뒤, 고친 곳만 다시 본 것
      put 점검 "$s · $c · 찾음 $f · 남음 $l · $* · $(now)"
      [ "$l" = 0 ] || echo "남은 $l개의 내용은 $MINE/ 에만 적는다. 공개 기록에는 수만 남긴다."
      [ "$s" = 전체 ] || for b in HEAD main master; do
        git merge-base --is-ancestor HEAD "refs/remotes/origin/$b" 2>/dev/null || continue
        echo "주의: 이 코드는 이미 main에 올라가 있다. /security-review는 main에 없는 변경만 보므로 볼 것이 없어 0개였을 수 있다. 그랬다면 Claude에게 \"$from\"라고 시키고 다시 적는다."
        break
      done ;;
    *) die "$how" ;;
  esac
  note "점검 | $v"
  echo "$v 점검을 $LOG 에 적었다. 점검한 뒤에 코드를 고치면 다시 보고 다시 적는다."
}

check() { # check 버전 커밋
  v=$1 c=$(git rev-parse -q --verify "$2^{commit}") || die "$2 을(를) 찾지 못했다."
  why=
  no() { why="$why
  - $*"; }
  log=$(git show "$c:$LOG" 2>/dev/null | tr -d '\r')
  entry=$(printf '%s\n' "$log" | sed -n "/^## $(echo "$v" | sed 's/[.[*^$/]/\\&/g')\( .*\)\{0,1\}\$/,/^## /p")
  if [ -z "$entry" ]; then
    no "$LOG 에 '## $v' 항목이 없다. 세 줄을 쓰고 커밋한다."
  else
    for k in '정한 것' '덴 것' '다음 제품에게'; do
      x=$(printf '%s\n' "$entry" | sed -n "s/^- $k: *//p" | head -n 1)
      case $x in
        '') no "'$k' 줄이 비어 있다." ;;
        없음*) [ "$k" != '다음 제품에게' ] || no "'$k'은(는) '없음'으로 둘 수 없다. 하나는 있다." ;;
        *) [ "$(printf '%s\n' "$log" | grep -cxF -- "- $k: $x")" = 1 ] || no "'$k' 줄이 전에 쓴 것과 똑같다." ;;
      esac
    done
    for k in 시험 점검; do
      x=$(printf '%s\n' "$entry" | sed -n "s/^- $k: *//p" | head -n 1)
      case $k:$x in
        시험:통과\ * | 점검:전체\ * | 점검:바뀐곳\ * | 점검:건너뜀\ *) t=$(echo "$x" | sed -n 's/^[^ ]* · \([0-9a-f]\{7,40\}\) .*/\1/p') ;;
        시험:실패*) no '마지막 시험이 실패했다.'; continue ;;
        *) t= ;;
      esac
      if [ -z "$t" ]; then
        [ $k = 시험 ] && no '시험 기록이 없다. sh memory/gate.sh test 시험명령' || no '보안 점검 기록이 없다. sh memory/gate.sh review 라고 치면 쓰는 법이 나온다'
        continue
      fi
      [ "$(printf '%s\n' "$log" | grep -cxF -- "- $k: $x")" = 1 ] || no "'$k' 줄이 전에 쓴 것과 똑같다."
      if ! git cat-file -e "$t^{commit}" 2>/dev/null; then
        no "${k}한 커밋 $t 이(가) 이 저장소에 없다."
      else
        y=$(changed "$t" "$c" | head -n 3)
        [ -z "$y" ] || no "${k}한 뒤에 바뀐 파일이 있다. 다시 ${k}한다: $(echo $y)"
      fi
    done
    seen=$x   # 마지막에 본 것이 점검 줄이다
    case $x in 바뀐곳*) printf '%s\n' "$log" | grep -q '^- 점검: 전체 · ' || no '전체를 본 적이 없다. 바뀐 곳만 보면 그 앞의 코드는 아무도 안 본 것이다. 한 번은 전체를 본다.' ;; esac
  fi
  [ -z "$(git ls-tree -r --name-only "$c" -- $MINE)" ] || no "$MINE 이 커밋에 들어 있다. 공개하면 안 된다."
  for f in $LOG memory/STATUS.md; do
    x=$(git show "$c:$f" 2>/dev/null | grep -nE '(^|[^0-9.])(10\.[0-9]{1,3}|192\.168|172\.(1[6-9]|2[0-9]|3[01]))\.[0-9]{1,3}\.[0-9]{1,3}|[A-Za-z0-9._-]+@[A-Za-z0-9-]+\.[A-Za-z]{2,}|gh[pousr]_[A-Za-z0-9]{20}|github_pat_|sk-[A-Za-z0-9_-]{20}|AKIA[0-9A-Z]{16}|-----BEGIN|[\\/]Users[\\/]|/home/[a-z]' | cut -d: -f1 | head -n 3)
    [ -z "$x" ] || no "$f 에 숨길 것(주소, 계정, 열쇠, 집 경로)처럼 보이는 줄이 있다: $(echo $x)번째 줄"
  done
  if [ -n "$why" ]; then
    note "막음 | $v |$(echo "$why" | tr '\n' ' ')"
    echo "발행을 막았다: $v$why" >&2
    return 1
  fi
  echo "발행해도 된다: $v"
}

passed() { # 통과한 기록 한 줄을 남기고, 세 줄을 다음 제품의 한 장에 올린다
  line="$(about 1) $1 | $(card) | 막힌 횟수 $(grep -c "막음 | $1 |" $MINE/gate.log 2>/dev/null) | 점검 $seen"
  note "통과 | $line"
  k=$(hkc) && code=$(about 1) && ask "$k" fill "$code" --from "$PWD" >&2 || { echo '세 줄을 옮길 기록 폴더가 이 컴퓨터에 없다. 나중에 기록 쪽에서 가져간다.' >&2; return 0; }
  echo "- $(now) | $line" >>"$k/knowledge/gate-log.md"
  who=$(git log -1 --format=%an) mail=$(git log -1 --format=%ae) ver=$1
  if (cd "$k" && set -- knowledge/gate-log.md
    for f in "knowledge/records/lessons/$code.md" "knowledge/records/decisions/$code.md"; do [ ! -f "$f" ] || set -- "$@" "$f"; done
    git add -- "$@" && git -c user.name="$who" -c user.email="$mail" commit -q -m "$code $ver 세 줄" -- "$@") >/dev/null 2>&1
  then echo "세 줄을 기록에 옮겼다. 다른 컴퓨터에서도 보이게 하려면 $k 에서 git push 한다." >&2
  else echo "세 줄을 기록에 옮겼지만 커밋하지 못했다: $k" >&2; fi
  return 0
}

case $1 in
  start) start ;;
  test) shift; runtest "$@" ;;
  review) shift; review "$@" ;;
  check) [ -n "$2" ] || die '버전을 적는다. 예: sh memory/gate.sh check v0.1.0'
    door; at=HEAD; git rev-parse -q --verify "refs/tags/$2" >/dev/null && at=refs/tags/$2
    check "$2" "$at" ;;
  hook) bad=0
    while read -r _ sha ref _; do
      case $ref in refs/tags/v[0-9]*) ;; *) continue ;; esac
      case $sha in *[!0]*) ;; *) continue ;; esac   # 태그를 지우는 push
      if check "${ref#refs/tags/}" "$sha" </dev/null >&2; then passed "${ref#refs/tags/}" </dev/null; else bad=1; fi
    done
    exit $bad ;;
  *) sed -n '2,6s/^# \{0,1\}//p' "$0" ;;
esac
