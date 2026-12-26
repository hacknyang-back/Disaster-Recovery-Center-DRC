# 두 자리의 약속

리눅스 자리와 Windows 자리가 함께 지키는 것입니다. 고치는 것은 공통(리눅스 자리)뿐입니다. 바꿔야 하면 `docs/windows/REQUESTS.md`에 적어 주세요.

| 폴더 | 담는 것 |
|---|---|
| `schema/` | 자료 모양(JSON Schema). Go의 형에서 만듭니다: `go run ./tools/contracts` |
| `examples/good` | 읽혀야 하는 예 |
| `examples/bad` | 거절해야 하는 예. 까닭은 `expect.json` |
| `errors.json` | 엔진 오류의 이름, 다시 해도 되는지 |
| `samples/` | 버전마다 남기는 작은 사본 하나. 옛 사본을 새 노아가 여는지 보는 데 씁니다 |
| `tests/` | 약속 시험 C1~C12. 두 자리가 똑같이 돌립니다: `go test ./contracts/tests` |
