# Windows에서 확인하지 못한 것

리눅스 자리가 만든 첫 모양이다. 여기부터는 Windows 자리가 고친다.

모두 **NOT RUN**. 리눅스에서 `GOOS=windows go vet ./...`로 빌드가 되는지만 봤다.

- 약속 시험 C1~C6, C10~C12 (`go test ./contracts/tests`)
- Windows용 Kopia의 주소와 SHA-256 (`third_party/engine.json`에 아직 없다)
- 되살리는 엔진의 쓰기 울타리, 파일의 ChangeTime, 사본 속 Windows식 위험한 이름(할 일은 STATUS.md)
- 되살린 폴더의 비교에서 빼야 할 것(권한, 대체 데이터 흐름, 짧은 이름)
