# 버전마다 남기는 표본

`0.1.0/` 같은 폴더 하나가 그 버전이 만든 진짜 사본 하나입니다. 뒤 버전은 모든 표본을 열어 되살리고 `want.txt`와 견줘야 합니다(`cmd/drc`의 `TestOldSamples`).

- `repo/` 보관하는 곳 그대로
- `paper.txt` 복구 종이의 암호 두 줄. **이 표본만 여는 시험용 암호**입니다. 자료도 지어낸 것입니다
- `want.txt` 원본 파일의 SHA-256

`0.2.0`부터는 `db/`도 있습니다. 지어낸 작은 PostgreSQL DB의 사본입니다. 그 안의 `want.txt`는 만들 때 물어본 답(건수, 금액 합계, 줄 전체의 md5)이고, `TestOldDatabaseSamples`가 되살린 DB를 켜서 다시 물어봅니다. `0.6.0`부터는 `mariadb/`와 `mysql/`도 있습니다(`TestOldMySamples`).

만들기: `python3 -I tools/sample/make.py <drc가 있는 폴더> <버전> [PostgreSQL [MariaDB [MySQL XtraBackup]]]`. 뒤의 것은 프로그램이 든 `bin` 폴더입니다. 한 번 남긴 표본은 고치지 않습니다.
