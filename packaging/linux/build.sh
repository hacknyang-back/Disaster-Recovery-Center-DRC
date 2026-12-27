#!/bin/sh
# 배포 묶음을 만든다. 같은 코드에서는 언제나 같은 파일이 나온다.
#   packaging/linux/build.sh 0.1.0   →  dist/noah-0.1.0-linux-amd64.tar.gz 와 dist/SHA256SUMS
set -eu
v=${1:?버전을 적어 주세요}; cd "$(dirname "$0")/../.."
name="noah-$v-linux-amd64"; at=$(git log -1 --format=%ct); d="dist/$name"
rm -rf dist; mkdir -p "$d/bin"
for p in drc drc-fetch drc-drill drc-guard; do
  CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -buildvcs=false -ldflags "-s -w -buildid= -X github.com/hacknyang-back/Disaster-Recovery-Center-DRC/internal/app.Version=$v" -o "$d/bin/$p" "./cmd/$p"
done
cp LICENSE third_party/THIRD_PARTY.md packaging/linux/install.sh "$d/"
# 실행 파일 안에 든 남의 것은 그 라이선스의 글을 함께 준다(BSD, MIT, MPL)
mkdir "$d/licenses"; cp "$(go env GOROOT)/LICENSE" "$d/licenses/go.txt"
go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}}|{{.Dir}}{{end}}{{end}}' ./cmd/... | sort -u | while IFS='|' read -r m dir; do
  cp "$dir/LICENSE" "$d/licenses/$(echo "$m" | tr / _).txt"
done
chmod 644 "$d"/licenses/*
chmod 755 "$d/install.sh" "$d"/bin/*; chmod 644 "$d/LICENSE" "$d/THIRD_PARTY.md"
tar --sort=name --owner=0 --group=0 --numeric-owner --mtime="@$at" -C dist -cf - "$name" | gzip -n9 > "dist/$name.tar.gz"
rm -rf "$d"; cd dist; sha256sum "$name.tar.gz" > SHA256SUMS; cat SHA256SUMS
