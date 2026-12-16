# Hangpt 백엔드

Go 표준 라이브러리 `net/http`로 API를 실행합니다. `sqlc`가 SQL 쿼리를 Go 코드로 생성하고 `pgx/v5`가 PostgreSQL에 연결합니다.

## 브랜치 운영

1. 일상 작업은 `develop`에서 진행하고 로컬에서 검증합니다.
2. `develop`에서 `main`으로 Pull Request를 열고, 검토를 마치면 병합합니다.
3. 실제 Tunnel에 연결된 서버에는 병합된 `main`의 커밋을 운영 Compose로 배포합니다. GitHub에 푸시하거나 Pull Request를 병합하는 것만으로 배포되지는 않습니다.

실제 환경 파일과 관리자 비밀번호 파일, DB 백업은 Git에서 제외합니다. 로컬 설정은 커밋된 `.env.example`을 참고합니다.

## 로컬 실행

Docker Compose가 필요합니다. 처음 실행할 때 `.env.local`을 만들고 `POSTGRES_PASSWORD`에 로컬 DB 비밀번호를 넣습니다. `JWT_SECRET`에는 `openssl rand -hex 32`로 생성한 서명 키를 넣습니다. 두 값은 Git에서 제외되는 `.env.local`에 저장합니다.

```sh
(umask 077; cp -n .env.example .env.local)
```

프로젝트 디렉터리에서 API를 빌드하고 PostgreSQL을 시작합니다. Compose는 `db/schema.sql`을 적용한 뒤 API를 시작합니다. 기존 로컬 볼륨에도 초기 스키마를 적용하며, `schema` 컨테이너는 성공 시 코드 `0`으로 종료합니다. Go 코드를 바꾼 뒤에도 같은 명령으로 다시 빌드합니다.

```sh
docker compose --env-file .env.local -f compose.local.yaml up -d --build --wait
```

기본 포트에서 아래 명령으로 연결을 확인합니다. `/healthz`는 SQL 쿼리 성공 시 `200 OK`와 `ok`를 반환하고, DB에 접속할 수 없으면 `503 Service Unavailable`을 반환합니다.

```sh
curl -i http://127.0.0.1:8080/healthz
```

`.env.local`의 `APP_PORT`와 `POSTGRES_PORT`는 호스트에서 접근할 때 쓰는 포트입니다. API 컨테이너는 Compose 네트워크에서 `db:5432`로 DB에 연결합니다. 호스트에 공개되는 포트는 `127.0.0.1`에만 바인딩됩니다.

```sh
docker compose --env-file .env.local -f compose.local.yaml ps
docker compose --env-file .env.local -f compose.local.yaml down
```

`down` 후에도 DB 데이터는 `hangpt_postgres_data` 볼륨에 남습니다. PostgreSQL 이미지는 볼륨을 처음 초기화할 때 환경 파일의 계정과 비밀번호를 적용합니다.

## Go 린터와 포맷터

저장소 루트에서 [공식 설치 스크립트](https://golangci-lint.run/docs/welcome/install/local/)로 `.golangci-lint-version`에 고정한 버전을 설치합니다. 스크립트는 플랫폼에 맞는 공식 바이너리와 체크섬을 내려받습니다. 프로젝트의 Git 제외 디렉터리인 `bin/`에 설치하므로 시스템에 이미 설치한 도구와 함께 사용할 수 있습니다.

```sh
(
  set -e
  lint_version=$(cat .golangci-lint-version)
  lint_installer=$(mktemp)
  trap 'rm -f "$lint_installer"' EXIT
  curl -fsSL "https://raw.githubusercontent.com/golangci/golangci-lint/$lint_version/install.sh" -o "$lint_installer"
  sh "$lint_installer" -b ./bin "$lint_version"
)
export PATH="$PWD/bin:$PATH"
golangci-lint version
```

```sh
golangci-lint config verify
golangci-lint linters
golangci-lint run ./...
golangci-lint fmt --diff
```

`gofmt`로 Go 구문을 정리하고 `goimports`는 외부 라이브러리와 `github.com/hangpt` 모듈의 import를 별도 그룹으로 정리합니다. 표준 `// Code generated … DO NOT EDIT.` 표식이 있는 파일은 린터 진단과 GolangCI-Lint 포맷 대상에서 제외합니다. 테스트는 검사 대상입니다.

`golines`는 탭을 4칸으로 계산해 120자를 목표로 긴 Go 코드를 줄바꿈합니다. 주석과 구조체 태그의 자동 줄바꿈은 끄고, 긴 문자열 등은 그대로 둘 수 있습니다. `wsl_v5`는 에러 검사 앞의 불필요한 빈 줄과 블록 시작·끝의 빈 줄을 검사합니다. 처리 단계 사이의 빈 줄은 코드 흐름에 맞춰 둡니다.

```sh
./bin/golangci-lint fmt
./bin/golangci-lint run --enable-only=wsl_v5 --fix ./...
git diff
```

첫 명령은 포맷을 파일에 적용합니다. 두 번째 명령은 포맷에 더해 선택한 여백 린터의 자동 수정을 적용합니다. 수정 전후에 diff를 검토합니다. 보안 규칙은 `golangci-lint run --enable-only=gosec ./...`로 별도로 실행해 경고의 맥락을 확인합니다. CI는 고정 버전으로 스키마와 전체 린터를 검사하며 Go 테스트, Race Detector, 모듈 검증, `go vet`도 실행합니다.

VS Code에서는 공식 Go 확장(`golang.go`)을 설치하고 저장소 루트를 엽니다. 프로젝트 설정은 `golangci-lint-v2` 도구 항목과 저장 시 포맷에 모두 `bin/golangci-lint`를 연결합니다. 수동 설치 바이너리의 이름은 `golangci-lint`이며, 확장의 `Go: Install/Update Tools`가 설치하는 `golangci-lint-v2`는 v1과 공존하기 위한 이름입니다. 이 프로젝트에서는 위에서 설치한 고정 버전 하나를 사용합니다.

저장 시 `golangci-lint fmt --stdin`이 소스의 줄바꿈을 바꿉니다. 120열 눈금과 Word Wrap은 화면 표시 기능입니다. 패키지 단위 저장 검사는 `--fast-only`를 사용하며 v2.16.0의 `wsl_v5`는 CLI와 CI의 전체 검사에서 실행됩니다. 여백 린터의 자동 수정은 위의 명령으로 별도 실행합니다. gopls의 진단과 편집 기능은 계속 사용할 수 있습니다.

## 패키지 경계와 회귀 검사

| 패키지 | 책임과 의존성 경계 |
| --- | --- |
| `cmd/api`, `internal/auth` | 서버·미들웨어 조립과 HTTP 인증·인가를 담당합니다. 기존 의존 방향을 유지합니다. |
| `internal/access` | IP 차단 조회와 규칙 관리, CIDR 검증·마스킹, 현재 연결 자기 차단 방지, 각 저장소 작업의 2초 제한을 담당합니다. |
| `internal/access/postgres` | 같은 sqlc Queries로 접근 규칙 SQL을 실행하고 DB 반환값과 중복·미존재 결과를 접근 제어 모델로 변환합니다. |
| `internal/auth/ratelimit` | 시간 크레딧, 버킷 차감, TTL과 동시성 정책을 담당합니다. 표준 라이브러리만 허용하며 `net/http`와 `database/sql` 계열은 제한합니다. 외부 테스트 파일 `account_test.go`만 실제 사용자 이름 정규화 계약을 확인하기 위해 `auth`와 `ratelimit`를 가져올 수 있습니다. |
| `internal/requestctx`, `internal/httpx` | 각각 요청 단위 값 저장·조회, HTTP 변환을 담당하며 표준 라이브러리만 허용합니다. |
| `internal/db` | PostgreSQL 데이터 접근을 담당합니다. 직접 작성한 Go 소스의 인증·HTTP 역방향 import를 제한합니다. 현재 sqlc 생성 파일은 기존 생성 코드 제외 규칙이 적용되어 depguard 검사 범위에서 빠집니다. |

`depguard`는 위 경계의 직접 import를 검사합니다. 적용 경로는 설정 파일 위치를 기준으로 하므로 VS Code의 패키지별 빠른 검사에도 적용됩니다. Go 회귀 테스트는 모의 DB를 통과하는 HTTP 응답과 로그, 인증·인가, 고정 시계로 재현한 버킷 정책 및 해시 슬롯 동작을 확인합니다. 실제 Tunnel의 신뢰 경로, 운영 DB 및 로그 수집 설정, 운영 부하에서의 지연과 메모리는 별도 환경에서 관찰해야 합니다.

`POST /auth/login`은 `API.Login`에서 본문을 검증하고 검증된 IP와 요청 Context를 `loginService`에 전달합니다. 서비스는 자격 증명과 취소 상태를 확인하고, 요청 제한을 평가한 뒤 사용자 조회, 실제 또는 Dummy Argon2id 검증, JWT 발급을 수행합니다. 핸들러가 서비스 결과를 기존 HTTP 상태·본문·헤더로 변환합니다.

`loginService`는 사용자 조회에 필요한 `loginUserStore` 인터페이스만 사용합니다. `auth.New`는 같은 `*db.Queries`를 쓰는 `sqlcLoginUserStore`를 조립합니다. 이 어댑터는 `GetLoginUser` 결과를 로그인에 필요한 ID와 해시로 변환하고, `pgx.ErrNoRows`를 조회 장애와 구분합니다. 서비스는 인증 API 인스턴스마다 한 번 생성되어 Rate Limiter와 설정된 해시 슬롯을 요청 간에 공유합니다. API 프로세스의 기본 해시 슬롯은 두 개입니다.

`depguard`는 `login.go`와 `password.go`에서 HTTP 및 DB 구현의 직접 import를 제한합니다. 같은 `auth` 패키지의 다른 파일에 있는 함수를 통한 간접 의존은 코드 리뷰와 유스케이스 테스트로 점검합니다.

접근 제어는 `cmd/api`에서 서비스와 PostgreSQL 어댑터를 한 번 조립해 접근 미들웨어와 관리자 API에 공유합니다. 서비스가 `RuleStore` 계약을 소유하고, PostgreSQL 어댑터가 그 계약과 sqlc에 의존합니다. 프록시 신뢰, HTTPS 리다이렉트·HSTS, `/healthz` 예외, 관리자 인가, 응답 변환과 감사 로그는 HTTP 계층에서 처리합니다. DB 작업 Context는 저장소 호출이 끝날 때 해제하며, 감사 로그는 요청 Context를 사용합니다.

Phase B의 로그인 검사는 특정 파일의 import를 대상으로 하고, 접근 제어는 별도 Go 패키지와 패키지 디렉터리 전체를 대상으로 합니다. 코어와 코어 테스트는 표준 라이브러리를 사용하며 HTTP와 SQL import를 제한합니다. 어댑터와 어댑터 테스트에는 접근 제어 계약, sqlc, pgx 의존성을 허용합니다. 규칙은 직접 import를 검사하며, 정책과 SQL의 실제 동작은 서비스·어댑터·HTTP 회귀 테스트로 검증합니다. `internal/db`의 sqlc 생성 파일은 기존 생성 코드 제외 규칙을 따릅니다.

## 운영 서버

운영 프로젝트 `hangpt-prod`는 `.env.prod`, 전용 네트워크, `hangpt-prod_postgres_data` 볼륨을 사용합니다. Go 바이너리는 멀티스테이지 빌드로 만들고 Alpine 런타임에서 일반 사용자로 실행합니다. 운영 API와 PostgreSQL은 Docker 네트워크에서만 수신합니다. API는 스키마 소유자와 분리된 `hangpt_app` 역할로 접속합니다. `.env.prod`에는 기존 DB 설정과 JWT 키 외에 별도로 생성한 `POSTGRES_APP_PASSWORD`가 필요합니다.

```sh
docker compose --env-file .env.prod -f compose.prod.yaml up -d --build --wait
docker compose --env-file .env.prod -f compose.prod.yaml ps --all
```

새 운영 관리자를 생성할 때는 `.env.prod`에 `BOOTSTRAP_ADMIN_USERNAME`을 지정하고, 권한이 제한된 `.admin-password.prod` 파일에 15자 이상의 비밀번호를 저장합니다. 이 변수는 아래 명령에만 쓰이며 이미 생성된 관리자의 아이디는 바꾸지 않습니다.

```sh
docker compose --env-file .env.prod -f compose.prod.yaml run --rm --no-deps -T bootstrap-admin < .admin-password.prod
```

Cloudflare Tunnel에 연결할 운영 호스트명은 `.env.prod`의 `APP_PUBLIC_HOST`에 지정합니다. Tunnel 원본 URL은 `http://api:8080`입니다. `APP_PORT`를 변경하면 Tunnel 원본 URL의 포트도 맞춥니다. `.env.prod`에 Tunnel 자격 증명 `TUNNEL_TOKEN`을 저장한 뒤 연결기를 시작합니다.

```sh
docker compose --env-file .env.prod -f compose.prod.yaml --profile tunnel up -d --wait
```

운영 접근 제어는 전용 Tunnel 네트워크의 `cloudflared` 주소에서 온 요청의 `CF-Connecting-IP`를 사용합니다. Go는 해당 주소에서 전달한 외부 HTTP 요청을 운영 호스트의 HTTPS 주소로 리다이렉트합니다. 다른 연결은 직접 연결 IP를 사용합니다. 공개 연결을 일시 중지할 때는 해당 Tunnel 연결기를 중지합니다.

```sh
docker compose --env-file .env.prod -f compose.prod.yaml stop cloudflared
```

운영 백업 파일에는 사용자 비밀번호 해시 등 운영 데이터가 포함됩니다. 접근 권한이 제한된 경로에 보관합니다.

```sh
(umask 077; docker compose --env-file .env.prod -f compose.prod.yaml exec -T db sh -ec \
  'pg_dump -Fc -U "$POSTGRES_USER" -d "$POSTGRES_DB"' > hangpt-prod.dump)
```

## 요청 로그

Go API는 서버에서 생성한 `X-Request-ID`를 응답에 넣습니다. 같은 ID를 Docker 로그에서 검색하면 HTTP 메서드, 라우트 경로, 상태 코드, 처리 시간(`duration_ms`)을 확인할 수 있습니다.

```sh
docker compose --env-file .env.local -f compose.local.yaml logs -f api
```

요청 로그는 등록된 라우트 경로를 기록하고, 일치하는 라우트가 없으면 `unmatched`로 기록합니다. 쿼리 문자열, 요청 본문, 인증 헤더는 로그에서 제외합니다. 주기적으로 실행되는 정상 `/healthz` 요청은 생략하고 실패 응답은 기록합니다.

로그인 요청이 가중 IP 비용을 내고 제한기를 통과하거나 제한에 걸리면 같은 컨테이너 요청 로그에 `login_rate_outcome`(`weighted` 또는 `limited`)과 `login_rate_reasons`가 추가됩니다. 사유는 `ip_budget`, `global_budget`, `ip_capacity`, `account_capacity`, `account_depleted` 중 하나 이상입니다. 계정 이름과 IP는 이 필드에 기록하지 않습니다. 관리자 화면의 최근 200건과 HTTP 에러 응답은 기존 형식을 유지합니다.

해시 슬롯 포화와 해시 검증 오류는 같은 로그의 `login_hash_outcome`에 각각 `saturated`, `error`로 기록됩니다. 일반적인 비밀번호 불일치는 이 필드를 추가하지 않습니다. 로그에는 비밀번호, 해시 문자열, JWT, 요청 본문을 기록하지 않습니다.

응답 상태를 쓰지 않고 정상 종료하면 `200`으로 기록합니다. 응답 전에 요청 Context가 취소되면 로그와 관리자 목록에만 `499`로 표시합니다. 요청 전체의 기한이 지났고 응답 상태를 아직 쓰지 않았다면 `503`을 반환합니다. 로그인은 `{"error":"request deadline exceeded"}`를 반환하고, 핸들러가 응답을 쓰지 않고 끝난 경우 요청 로거가 일반 텍스트 응답을 작성합니다. 로그의 `request_context_error`는 핸들러가 끝날 때 관찰한 요청 Context 상태를 `canceled` 또는 `deadline_exceeded`로 표시합니다. 응답에 이미 기록된 상태는 유지합니다. 로그인 DB 조회에만 적용된 2초 제한이 초과되면 기존 `503` 및 `{"error":"authentication unavailable"}`를 반환합니다. 요청 Context에 기한 초과가 없으면 `request_context_error`도 기록하지 않습니다.

## HTTP 요청 처리 순서

```text
요청 로그 → HTTPS·클라이언트 IP·CIDR 검사 → ServeMux
  공개   → 웹·정적 파일 / Health Check / 로그인
  인증   → JWT 검증·현재 사용자 조회 → /users/me
  관리자 → JWT 검증·현재 사용자 조회 → ADMIN 확인 → 관리자 API
```

`/healthz`는 클라이언트 IP 검증과 CIDR 검사 없이 DB 쿼리를 수행합니다. 신뢰된 프록시에 대한 HTTPS 리다이렉트와 HSTS는 그 앞에서 처리합니다. 다른 요청은 직접 연결 주소와 신뢰된 프록시 헤더를 검사해 정규화된 IP를 결정합니다. 이 IP는 CIDR 조회, 로그인 제한, 관리 화면의 연결 IP 표시 및 자기 차단 방지에 공통으로 사용합니다.

`internal/requestctx`의 `ID`와 `ClientIP`, `auth.UserFromContext`로 요청 정보를 조회합니다. HTTP 인증은 DB 조회에만 별도 제한 시간을 적용하고, 다음 핸들러에는 원래 요청의 취소 신호와 Deadline을 전달합니다. 관리자 API를 추가할 때는 `adminAPI.register`의 목록에 등록합니다. 이 함수가 목록의 각 핸들러에 인증·인가를 적용합니다. 모든 경로를 하나의 `ServeMux`에 메서드와 함께 등록해 기존 `404`·`405`와 `PathValue` 처리를 유지합니다. 로거가 받은 요청에 `Pattern`이 없으면 같은 mux에서 로그용 패턴을 조회합니다. 로그인 제한 결과의 기록과 조회는 한 요청 안에서 동기적으로 일어납니다.

## 최초 관리자와 인증 API

관리자는 컨테이너 안의 CLI로 생성합니다. 암호는 표준 입력으로 전달하고 `.admin-password`는 로컬에서만 보관합니다. 같은 아이디가 있으면 CLI는 작업을 중단합니다. 이미 비밀번호 파일을 생성했다면 첫 줄을 건너뜁니다.

```sh
(umask 077; set -C; openssl rand -hex 24 > .admin-password)
docker compose --env-file .env.local -f compose.local.yaml exec -T api hangpt create-admin admin < .admin-password
```

`POST /auth/login`은 `username`과 `password`를 받아 `access_token`, `token_type`, `expires_in`을 반환합니다. `GET /users/me`는 Bearer 토큰을 받아 현재 계정의 `id`, `username`, `role`을 반환합니다. 아이디는 소문자로 정규화하며 역할의 기본값은 `USER`입니다.

브라우저에서 `http://127.0.0.1:8080/`을 열고 `admin`과 `.admin-password`의 비밀번호로 로그인할 수 있습니다. 화면에는 아이디와 권한이 표시됩니다. JWT를 브라우저 저장소에 보관하지 않으므로 새로고침하면 로그인 화면으로 돌아갑니다.

### 관리자 화면

`ADMIN`으로 로그인한 뒤 **관리 화면**을 엽니다. 요청 로그는 API 프로세스의 최근 200건을 표시하며 경로, 요청 ID, 상태 코드로 필터링할 수 있습니다. API를 재시작하면 화면의 목록은 새로 쌓입니다. 컨테이너의 요청 로그는 Docker 로그에서 조회합니다.

접근 제어에서 IPv4·IPv6 CIDR을 추가하면 해당 범위에서 오는 요청을 `403`으로 거부합니다. 규칙은 PostgreSQL에 저장되고, 목록에서 해제하면 다음 요청부터 반영됩니다. 서버는 화면에 표시된 IP를 사용합니다. Docker를 경유하는 로컬 요청은 여러 사용자가 동일한 IP로 보일 수 있습니다. 현재 관리자 IP를 포함한 CIDR은 추가할 수 없습니다. `/healthz`는 DB 상태를 확인하기 위해 이 차단 규칙의 적용 범위에서 제외됩니다. 규칙 조회에 실패하면 그 외 요청은 `503`으로 거부됩니다.

`GET /admin/requests`과 `GET/POST /admin/access-rules`, `DELETE /admin/access-rules/{id}`는 서버에서 현재 `ADMIN` 역할을 요구합니다. 규칙 변경은 작업자의 사용자 ID와 규칙 ID로 Docker 로그에 남습니다. 외부 공개 전에 `/admin/` 경로의 접근 정책과 신뢰할 프록시 경로를 별도로 설정합니다.

연결 IP가 바뀌어 관리 화면에 접근할 수 없으면 Mac의 로컬 Docker에서 다음 명령으로 차단 규칙의 ID를 확인할 수 있습니다.

```sh
docker compose --env-file .env.local -f compose.local.yaml exec db sh -c \
  'psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" -c "SELECT id, network FROM access_rules ORDER BY id"'
```

복구가 필요할 때는 해당 ID의 규칙을 PostgreSQL에서 해제한 뒤 다시 로그인합니다.

### 터미널에서 인증 API 확인

아래 예시는 `jq`를 사용합니다.

```sh
hangpt_token=$(jq -cn --rawfile password .admin-password \
  '{username: "admin", password: ($password | rtrimstr("\n"))}' |
  curl -fsS -H 'Content-Type: application/json' --data-binary @- \
    http://127.0.0.1:8080/auth/login | jq -er .access_token)
printf 'Authorization: Bearer %s\n' "$hangpt_token" |
  curl -fsS -H @- http://127.0.0.1:8080/users/me
unset hangpt_token
```

비밀번호는 사용자별 랜덤 솔트를 사용한 Argon2id 해시로 저장합니다. JWT는 HS256으로 서명하고 15분 뒤 만료됩니다. API는 JWT 서명과 발급자, 대상, 만료 시간을 검증하고 현재 역할을 DB에서 읽습니다.

### 로그인 제한 설정과 응답

서버는 시작할 때 로그인 제한 정책을 한 번 생성해 모든 로그인 요청에 공유합니다. 초기값은 `cmd/api/main.go`에서 관리합니다. 로컬과 운영은 같은 초기값을 사용하고, 실행 중인 각 API 프로세스는 별도 상태를 갖습니다. 외부에 공개할 환경에는 HTTPS와 공유 로그인 요청 제한이 필요합니다.

| 버킷 | 버스트 | 토큰 1개 충전 시간 | TTL | 최대 엔트리 |
| --- | ---: | ---: | ---: | ---: |
| IP | 5 | 2초 | 2분 | 256 |
| 계정 | 5 | 5초 | 5분 | 512 |
| 프로세스 전역 | 5 | 1초 | — | — |

전역 한도는 기존 초당 1건과 버스트 5건을 유지합니다. IP는 여러 계정 이름을 사용해도 비용 1 기준으로 장기적으로 약 2초에 한 건을 허용합니다. 해당 계정의 토큰을 다 썼거나 계정 테이블에 자리가 없으면 IP에서 2토큰을 차감합니다. 계정 정책은 같은 정규화된 이름을 쓰는 요청에 적용되고, 사용자 존재 여부는 그 뒤에 조회합니다. 두 TTL은 빈 버킷의 충전 시간인 10초와 25초보다 깁니다. 모든 허용 요청은 전역 토큰 하나를 사용하므로 초기 설정에서 두 TTL 구간의 새 엔트리는 대략 `5 + 120 = 125`, `5 + 300 = 305`개가 상한입니다. 테이블 한도 256과 512는 이 계산에 여유를 둔 값입니다.

로그인은 `Cache-Control: no-store`를 설정하고, 8KiB 이내의 JSON과 필드를 검증합니다. 형식이 유효하면 검증된 IP와 정규화된 이름으로 토큰을 평가합니다. 제한을 통과한 요청은 사용자 조회 후 실제 또는 Dummy Argon2id 검증을 시도합니다. 파싱에 성공했지만 아이디나 비밀번호 형식이 잘못된 요청은 `401`로 끝나며 토큰을 사용하지 않습니다. 앞단 HTTP 파싱과 CIDR 조회에는 로그인 정책이 적용되지 않습니다.

거부 시 `429`와 `{"error":"too many login attempts"}`를 반환합니다. `Retry-After`는 정책의 대기 시간을 정수 초로 올림한 값입니다. 그 사이에 다른 요청이 토큰을 사용하면 더 기다릴 수 있습니다. 외부 응답에 개별 버킷 사유는 포함하지 않습니다. 검증된 IP가 없거나 정책이 오류를 반환하면 사용자 조회와 해시 검증을 중단하고 `503`을 반환합니다.

로그인은 정책 평가 직전과 평가를 마친 직후에 요청 Context를 확인합니다. 미리 취소된 요청은 토큰을 차감하거나 로그인 사용자 조회를 실행하지 않습니다. 취소 확인 직후에 취소가 도착하면 이미 토큰을 차감했거나 DB 조회에 진입했을 수 있습니다. 반영된 차감은 유지하며, DB 조회에는 요청 취소가 전파됩니다.

### Argon2id 동시 실행 제한

서버는 시작할 때 API 인스턴스에 용량이 2인 채널 하나를 만들고 모든 HTTP 로그인에 공유합니다. DB 조회에서 실제 또는 Dummy Hash를 고른 뒤 `checkPassword`가 채널에 값을 보냅니다. 빈 슬롯이 있으면 지금 요청에서 해시를 검증하고 반환 즉시 값을 꺼냅니다. 가득 찼으면 대기 없이 `503`과 `{"error":"authentication unavailable"}`를 반환합니다. 슬롯 반환 시간을 예측할 수 없으므로 `Retry-After`는 설정하지 않습니다. 브라우저는 기존 로그인 오류 안내를 표시하고 버튼을 다시 활성화합니다.

슬롯 획득 전과 직후에 요청 취소를 확인합니다. 조회에 사용하는 2초 Context는 DB 작업이 끝나는 즉시 취소합니다. Argon2id 라이브러리의 `ComparePasswordAndHash`와 내부 `argon2.IDKey`에는 Context 취소 기능이 없습니다. 취소 확인 직후 연산이 시작될 수 있으며, 이미 실행 중인 해시는 연산이 끝날 때까지 슬롯을 보유합니다. 그 사이 요청이 취소됐다면 JWT 발급을 건너뜁니다.

Rate Limiter는 로그인 사용자 조회와 인증 경로에 진입하는 요청량을 제한합니다. 슬롯은 해시 검증을 실행하는 동안만 사용하고 DB 조회와 JWT 발급에는 사용하지 않습니다. 슬롯이 가득 찬 요청도 이미 DB 조회를 수행했으므로 허용에 사용한 토큰을 유지합니다. 환불하려면 IP·계정·전역 차감과 TTL을 동시 요청에서도 안전하게 복구하는 정책이 추가로 필요합니다. DB 연결 수, CIDR 조회, HTTP 파싱, 프로세스 전체 메모리에는 각각 별도 제한이 필요합니다.

### 로그인 제한 개선 기준선

2026-12-06에 별도 로컬 Docker 프로젝트와 테스트 계정으로 기존 `x/time/rate` 로그인 경로를 측정했습니다. 가득 찬 버킷에 8건을 동시에 보낸 뒤 5.2초를 쉬고, 125ms 간격으로 160건을 보냈습니다. 지속 요청은 최대 4건을 동시에 진행하는 조건이었습니다.

| 측정 구간 | 로그인 `200` | 제한 `429` | 성공 응답 지연 |
| --- | ---: | ---: | --- |
| 동시 8건 | 5 | 3 | p50 40.29ms, p95 54.59ms |
| 20초간 160건 | 24 | 136 | p50 36.08ms, p95 49.36ms |
| 지속 구간의 첫 5초 이후 15초 | 15 | 104 | 성공 초당 1.00건 |

API 컨테이너의 cgroup 메모리는 유휴 시점 `memory.current` 34.18MiB, 동시 요청 직후 누적 `memory.peak` 133.46MiB, 지속 구간 종료 시 누적 피크 207.18MiB였습니다. 이 값은 API 컨테이너 전체의 누적 메모리 지표입니다.

#### HTTP 통합 전후 측정

2026-12-09에 `c5354a0`과 다중 버킷 연동 후 코드를 별도 로컬 Docker 프로젝트로 각각 한 번 측정했습니다. 동일한 단일 IP·계정, 동시 8건, 5.2초 휴식, 125ms 간격 160건을 사용했습니다. 지속 구간의 실제 경과 시간은 변경 전 20,000.25ms, 변경 후 20,000.44ms였습니다.

| 구간 | 이전 `200` / `429` | 통합 후 `200` / `429` | 이전 → 통합 후 `200` p50 / p95 | 이전 → 통합 후 `429` p50 / p95 |
| --- | ---: | ---: | ---: | ---: |
| 동시 8건 | 5 / 3 | 5 / 3 | 38.03 / 39.26 → 43.03 / 43.50ms | 8.55 / 8.99 → 9.37 / 9.93ms |
| 지속 160건 | 24 / 136 | 8 / 152 | 43.09 / 52.22 → 43.93 / 52.35ms | 3.39 / 5.65 → 2.92 / 5.08ms |

첫 5초를 제외한 지속 구간에서는 성공 요청이 명목 15초에 15건에서 5건으로 줄었습니다. API 컨테이너의 메모리는 유휴 `memory.current` 44.13 → 31.87MiB, 지속 구간 종료 직후 `memory.current` 79.71 → 61.21MiB, 시작 후 누적 `memory.peak` 147.77 → 209.82MiB였습니다. 다른 정책으로 허용된 요청 수가 달랐고 이 값은 API 컨테이너 전체에서 한 차례 측정한 결과입니다. 이 실험에서 리팩터링 자체의 속도나 메모리 효과는 분리할 수 없습니다.

임시 PostgreSQL에서도 로그인, `/users/me`, 관리자 API의 인증 요구, 접근 규칙 생성·삭제, 잘못된 비밀번호와 존재하지 않는 계정의 동일한 `401`을 확인했습니다. 다중 IP·계정, 정확한 대기 시간, 용량 한도, 동시 처리와 거부 시 원자성은 고정 시계를 쓰는 HTTP 테스트로 검증합니다.

별도의 로컬 PostgreSQL 검증에서는 같은 JWT로 요청하면서 DB 역할을 `ADMIN → USER → ADMIN`으로 바꿨습니다. `/users/me`는 매번 현재 역할을 반환했고 관리자 API는 `200 → 403 → 200` 순으로 응답했습니다.

#### 로컬에서 HTTP 측정 재현

로컬 Docker Compose와 Node.js가 필요합니다. 프로젝트 루트에서 아래 명령을 실행하면 별도 프로젝트와 임시 테스트 계정으로 측정하고 종료 시 테스트용 컨테이너, API 이미지, DB 볼륨을 정리합니다. 예시는 비어 있는 로컬 포트 `18086`과 `15438`을 사용합니다.

```sh
(
  set -eu
  umask 077
  unset APP_PORT POSTGRES_PORT POSTGRES_DB POSTGRES_USER POSTGRES_PASSWORD JWT_SECRET
  docker_host=${DOCKER_HOST:-}
  if [ -n "${DOCKER_CONTEXT:-}" ] || [ -z "$docker_host" ]; then
    docker_host=$(docker context inspect --format '{{.Endpoints.docker.Host}}')
  fi
  case "$docker_host" in
    unix://*|npipe://*) ;;
    *) printf '%s\n' 'Use a local Docker socket' >&2; exit 1 ;;
  esac
  scratch=$(mktemp -d)
  project="hangpt-login-$(date +%s)-$$"
  compose() { docker compose -p "$project" --env-file "$scratch/env" -f compose.local.yaml "$@"; }
  trap 'compose down --volumes --rmi local; rm -f "$scratch/env" "$scratch/password"; rmdir "$scratch"' EXIT
  {
    printf '%s\n' APP_PORT=18086 POSTGRES_PORT=15438 POSTGRES_DB=baseline POSTGRES_USER=baseline
    printf 'POSTGRES_PASSWORD=%s\n' "$(openssl rand -hex 24)"
    printf 'JWT_SECRET=%s\n' "$(openssl rand -hex 32)"
  } > "$scratch/env"
  openssl rand -hex 24 > "$scratch/password"
  compose up -d --build --wait --wait-timeout 60
  compose exec -T api hangpt create-admin baseline-admin < "$scratch/password"
  compose exec -T api cat /sys/fs/cgroup/memory.current
  node scripts/login-baseline.mjs 18086 baseline-admin "$scratch/password"
  compose exec -T api cat /sys/fs/cgroup/memory.current /sys/fs/cgroup/memory.peak
)
```

스크립트는 로컬 루프백으로만 요청을 보내고 리다이렉트를 거부합니다. 동시 8건, 5.2초 휴식, 20초간 125ms 간격으로 160건을 재현합니다. 지속 구간에서 동시 요청 4건의 한도를 넘기 전에 중단하며 각 구간의 HTTP 상태 수(`200`, `429`, `503`), p50·p95, 동시 요청 최고치를 JSON으로 출력합니다. `503`이 슬롯 포화였는지는 API 요청 로그의 `login_hash_outcome`으로 확인합니다. API 컨테이너의 메모리는 별도로 측정합니다.

첫 cgroup 출력은 부하 직전 유휴 메모리입니다. 두 번째 출력은 부하 직후의 현재 메모리와 컨테이너 시작 이후 누적 피크를 바이트로 보여줍니다.

#### Argon2id 검증 재현

Linux ARM64 Go 1.27.4 컨테이너에서 Argon2id 검증만 5회 벤치마크한 결과 중앙값은 23.54ms/op, 약 19.00MiB/op, 36~37 allocs/op였습니다. `B/op`는 연산당 할당량으로, 위 컨테이너 메모리 지표와 별도로 비교합니다.

```sh
go test -run '^$' -bench '^BenchmarkArgon2idVerification$' -benchmem -benchtime=1s -count=5 ./internal/auth
```

#### Phase 2 실험 A · 해시 검증만 실행

2026-12-09에 Apple M2 Pro의 Docker Desktop Linux ARM64, Go 1.27.4, 컨테이너에 보이는 논리 CPU 12개에서 측정했습니다. 동시성별로 실제 비밀번호 검증 40건을 3회 반복했습니다. 표는 회차별 값의 중앙값이며 CPU 100%는 논리 코어 1개를 계속 사용한 정도입니다.

| 설정·관측 최대 동시 해시 | 검증/초 | 해시 p50 / p95 | CPU ms/op / 사용률 | 힙 피크 / 종료 MiB | GC 횟수 / 40건 |
| ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 40.67 | 23.55 / 25.06ms | 25.42 / 103.4% | 38.39 / 19.40 | 40 |
| 2 | 81.20 | 24.57 / 25.60ms | 24.99 / 202.7% | 76.41 / 38.41 | 21 |
| 4 | 155.30 | 25.66 / 26.65ms | 25.67 / 398.3% | 171.40 / 76.44 | 12 |
| 5 | 190.90 | 26.00 / 27.09ms | 25.99 / 496.0% | 190.40 / 114.40 | 9 |

연산당 누적 할당량은 모든 조건에서 약 19.00MiB였습니다. `B/op`는 연산당 누적 할당량을 뜻합니다. `HeapAlloc`에 해당하는 `heap/objects`는 살아 있거나 아직 해제되지 않은 힙 객체의 바이트 수이며, 여기서는 2ms마다 표본을 읽었습니다. RSS는 힙 외에 스택과 코드 등을 포함해 프로세스가 물리 메모리에 올린 페이지입니다. 컨테이너 `memory.current`와 `memory.peak`는 cgroup에 귀속되는 메모리의 현재값과 누적 최고값입니다. 이번 실험에서 RSS는 별도로 측정하지 않았습니다.

macOS 또는 Linux에서 직접 실행할 수 있습니다. 위 결과를 재현할 때는 Go 모듈 캐시를 준비하고, Docker에 마운트할 디렉터리에는 소스만 복사합니다.

```sh
go test -run '^$' -bench '^BenchmarkArgon2idConcurrency$' -benchmem -benchtime=40x -count=3 ./internal/auth

argon_src=$(mktemp -d)
tar -cf - go.mod go.sum internal | tar -xf - -C "$argon_src"
docker run --rm --network none -w /src \
  -v "$argon_src:/src:ro" -v "$(go env GOMODCACHE):/go/pkg/mod:ro" golang:1.27.4-trixie \
  go test -run '^$' -bench '^BenchmarkArgon2idConcurrency$' -benchmem -benchtime=40x -count=3 ./internal/auth
```

#### Phase 2 실험 B · 실제 HTTP와 PostgreSQL

같은 Docker 환경에서 조건마다 새 API·PostgreSQL 컨테이너와 임시 사용자로 동시 로그인 8건을 보냈습니다. Phase 1 작업 트리의 복사본을 기준으로, 버킷 설정은 네 조건에 동일하게 적용하고 조건별로 3회씩 실행했습니다. 임시 계측의 로그와 메모리 표본 읽기도 슬롯을 점유하지만, 해시 시간은 검증 함수만 측정했습니다. 표의 응답 수와 검증 수는 매 회차가 같았고, 메모리는 3회 중앙값입니다.

| 한도 | 전송 | `200` / `401` / `429` / `503` | 해시 시작 / 완료 / 최대 동시 | 유휴 / 해시 종료 시점 최대 표본 / 누적 피크 / 종료 500ms 후 (MiB) |
| --- | ---: | ---: | ---: | ---: |
| Phase 1 | 8 | 5 / 0 / 3 / 0 | 5 / 5 / 5 | 33.75 / 128.27 / 134.98 / 134.82 |
| 1 | 8 | 1 / 0 / 3 / 4 | 1 / 1 / 1 | 33.72 / 51.73 / 58.41 / 58.41 |
| 2 | 8 | 2 / 0 / 3 / 3 | 2 / 2 / 2 | 34.01 / 52.70 / 59.13 / 59.13 |
| 4 | 8 | 4 / 0 / 3 / 1 | 4 / 4 / 4 | 34.20 / 110.05 / 116.47 / 116.47 |

| 한도 | `200` p50 / p95 | `429` p50 / p95 | `503` p50 / p95 | 해시 p50 / p95 |
| --- | ---: | ---: | ---: | ---: |
| Phase 1 | 38.25 / 39.06ms | 9.74 / 9.86ms | — | 28.90 / 31.23ms |
| 1 | 34.27 / 34.27ms | 8.45 / 9.43ms | 9.45 / 9.77ms | 27.31 / 27.31ms |
| 2 | 31.79 / 33.43ms | 9.02 / 9.21ms | 8.98 / 9.30ms | 25.83 / 26.50ms |
| 4 | 35.25 / 35.58ms | 8.52 / 8.82ms | 9.64 / 9.64ms | 26.92 / 28.39ms |

표의 지연은 회차별 p50·p95의 중앙값입니다. 올바른 비밀번호로만 보낸 실험이어서 `401` 표본은 없습니다. 회차당 성공 표본이 최대 5건이므로 p95는 사실상 관측 최댓값입니다. 한도 2에서 컨테이너 피크는 58.71~74.56MiB였고, Phase 1은 132.94~135.08MiB였습니다. 한도 2는 해시를 3건 적게 수행했고 해시당 할당량은 실험 A에서 거의 같았습니다. 따라서 메모리 감소분에는 작업을 실행하지 않은 효과가 포함됩니다.

해시만 실행하면 동시성을 늘릴수록 처리량이 늘고 개별 지연과 힙 피크도 증가했습니다. 슬롯이 둘일 때 1개 조건보다 동일한 버스트에서 한 건을 더 처리했고, 4개 조건보다 포화 응답은 두 건 많았지만 메모리 피크 범위가 낮았습니다. 이 결과로 2개를 로컬 초기값으로 유지합니다. 실제 운영 트래픽에서의 적정값은 별도 관찰이 필요합니다.

소스 준비 회귀 테스트는 Node.js 표준 테스트 러너로 실행합니다. CI는 Node.js 26.15.0을 고정하고 실제 Phase 1 커밋과 현재 소스의 준비 결과를 확인합니다. 로컬에서도 Phase 1 커밋이 포함된 Git 이력이 필요합니다. 이 테스트는 Docker를 사용하지 않습니다.

```sh
node --test scripts/argon2id-experiment-source.test.mjs
```

아래의 HTTP 실험은 Phase 1 회귀 테스트 커밋을 아카이브하고, 각 실행마다 별도 임시 소스에 계측을 추가합니다. Phase 2에서는 생성자의 동시 실행 한도 인자만 바꿉니다. 생성자나 계측 지점을 하나로 특정할 수 없으면 중단합니다. 로컬 Docker 소켓과 루프백 포트 `18417`, PostgreSQL `15477`을 사용하며, 종료 시 각 실험의 임시 Compose 리소스를 정리합니다.

```sh
(
  set -e
  phase1_ref=48231fd5b2f2f6851e9779a57b7adcc0355f297c
  phase1_dir=$(mktemp -d)
  trap 'rm -rf "$phase1_dir"' EXIT
  git archive -o "$phase1_dir/source.tar" "$phase1_ref"
  tar -xf "$phase1_dir/source.tar" -C "$phase1_dir"
  for repetition in 1 2 3; do
    node scripts/argon2id-http-experiment.mjs "$phase1_dir" phase1
    for limit in 1 2 4; do
      node scripts/argon2id-http-experiment.mjs . "$limit"
    done
  done
)
```

### 로그인 제한 정책 코어

정책 코어와 테스트는 `internal/auth/ratelimit`에 있습니다. 호출자는 `ratelimit.New`에 설정, 시계 함수, 사용자 이름 정규화·검증 함수를 전달합니다. 인증에서 사용할 함수는 `auth.NormalizeUsername`입니다. 정책의 재시도 시간은 `time.Duration`이며 HTTP 헤더용 초 단위 변환은 `auth`의 HTTP 계층이 담당합니다.

IP와 계정은 각자 최대 엔트리 수와 TTL을 갖습니다. TTL은 빈 버킷이 완전히 충전되는 시간 이상이어야 합니다. 마지막으로 해당 버킷에서 토큰을 차감한 시각부터 TTL을 계산합니다. IP 맵이 가득 차면 신규 IP는 가장 이른 만료를 기다립니다. Account 맵이 가득 차면 신규 계정은 새 항목을 만들지 않고 가중 IP 비용을 사용합니다. 가중 요청이 허용돼도 계정 버킷의 TTL은 연장되지 않습니다.

유효한 요청마다 단일 Mutex를 잡은 뒤 시계를 한 번 조회합니다. 두 맵의 만료 목록은 마지막 차감 순서를 유지하므로 앞에서부터 만료된 항목만 지웁니다. 만료가 없는 요청의 맵·목록 처리는 평균 O(1)이고, 만료 항목이 `k`개인 요청의 청소 비용은 O(k)입니다. 메모리의 엔트리 수는 IP와 계정 한도의 합으로 제한됩니다. 요청이 없는 동안에는 만료 항목이 다음 유효한 요청까지 메모리에 남습니다.

정책 코어는 허용 여부, 재시도 시간, 내부 사유 플래그를 반환합니다. 각 후보 버킷을 값으로 복사해 평가하고 모든 필수 비용을 지불할 수 있을 때만 차감을 반영합니다. 요청 경로에 통합한 뒤에도 이 코어와 시간 모델은 그대로 사용합니다.

시계 함수는 정책의 수명 동안 같은 시간 소스에서 값을 반환해야 합니다. `time.Now` 값을 그대로 전달하면 비교와 시간 차이 계산에 단조 시각을 사용할 수 있습니다. 각 버킷은 자신의 마지막 충전 시각보다 이전 샘플에서 충전되지 않습니다. 새 차감의 TTL 기준 시각은 정책이 마지막으로 차감을 기록한 시각보다 앞당기지 않습니다. 이미 청소된 항목은 시계가 되돌아가도 복원되지 않으며, 같은 키가 나중에 허용되면 새 버킷이 만들어집니다. [Go의 단조 시계](https://pkg.go.dev/time#hdr-Monotonic_Clocks)

```sh
go test -race -count=100 ./internal/auth/ratelimit
go test ./internal/auth/ratelimit -run '^$' -bench '^BenchmarkPolicy(Fill|Cleanup)$' -benchtime=30x -benchmem
go test ./internal/auth/ratelimit -run '^$' -bench '^BenchmarkPolicyRetainedHeap$' -benchtime=5x -count=3

profile_dir=$(mktemp -d)
go test ./internal/auth/ratelimit -run '^$' -bench 'BenchmarkPolicyCleanup/8192-pairs/expired$' \
  -benchtime=50x -o "$profile_dir/ratelimit.test" \
  -mutexprofile "$profile_dir/mutex.pprof" -mutexprofilefraction=1
go tool pprof -top "$profile_dir/ratelimit.test" "$profile_dir/mutex.pprof"
```

`Fill`의 `B/op`는 두 맵을 채우는 동안 누적 할당된 바이트입니다. `Cleanup`은 준비 비용을 제외하고 16개 동시 요청의 완료 시간을 측정합니다. 잠금 경합은 같은 조건에서 `expired`와 `active`를 비교합니다. Go 배포판에 `go tool pprof`가 없으면 `(cd "$(go env GOROOT)/src/cmd/pprof" && go build -o "$profile_dir/pprof" .)`로 동봉된 도구를 빌드하고 `"$profile_dir/pprof"`를 실행할 수 있습니다.

`RetainedHeap`은 테스트 키를 준비한 뒤 기준값을 잡고, 두 맵을 채운 직후와 전체 만료 후 한 쌍을 다시 등록한 직후의 `HeapAlloc` 차이를 각각 GC 후 측정합니다. `full-heap-B/op`와 `post-expiry-heap-B/op`는 고정된 테스트 프로세스에서 관찰한 추정치입니다. 맵 엔트리 한도는 키 개수를 제한합니다. 실제 메모리에는 맵의 내부 저장 공간, 만료 목록, 키 문자열과 런타임 비용이 포함됩니다. 엔트리를 삭제한 뒤에도 맵의 저장 공간과 Go 런타임이 확보한 메모리가 남을 수 있습니다. 프로세스 RSS에는 스택 등 다른 메모리도 포함되므로 RSS를 비교할 때는 프로세스 수준에서 별도로 측정합니다. [Go의 메모리 지표](https://pkg.go.dev/runtime#MemStats)

## SQL 변경

`db/schema.sql`과 `db/queries.sql`을 수정한 뒤 아래 명령으로 `internal/db`를 갱신합니다. 이 작업에는 로컬 `sqlc`와 Go가 필요합니다. 생성기는 `sqlc` v1.21.0으로 확인했습니다. `db/schema.sql`은 초기 테이블 생성용입니다. 기존 테이블 정의가 바뀌면 해당 변경을 적용하는 마이그레이션이 필요합니다.

```sh
sqlc generate
go test ./...
```
