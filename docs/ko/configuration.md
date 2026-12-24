# 설정

[English](../configuration.md) | 한국어

ai-chat은 환경 변수로 설정합니다. 시작할 때 dotenv 파일(`-env-file`, 기본은 작업
디렉터리의 `.env`)이 있으면 함께 읽으며, 이미 설정된 환경 변수가 우선합니다. 주석이
달린 예시는 [`.env.example`](../../.env.example)에 있습니다.

크기는 바이트 수나 `KiB`/`MiB`/`GiB` 접미사로, 시간은 Go 형식(`45s`, `30m`,
`720h`)으로 씁니다. 값이 잘못되면 서버는 변수 이름을 밝히며 시작하지 않습니다(비밀
값은 출력하지 않습니다).

## 기본

| 변수 | 기본값 | 설명 |
|---|---|---|
| `DATABASE_URL` | (필수) | PostgreSQL URL. 비밀번호가 없으면 libpq 변수(`PGPASSWORD`, `PGPASSFILE`)를 씁니다. URL에 `pool_max_conns`가 없으면 연결 풀은 8개입니다. |
| `LISTEN_ADDR` | `:8080` | HTTP 리슨 주소. |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error`. `.env`가 아니라 프로세스 환경에서만 읽습니다. |
| `SHUTDOWN_TIMEOUT` | `60s` | SIGTERM 뒤 진행 중인 생성을 기다리는 시간. |
| `SHUTDOWN_DELAY` | `0s` | SIGTERM 뒤 리스너를 닫기 전에 (`/readyz`는 503인 채로) 계속 서비스하는 시간. 오케스트레이터가 preStop에서 이미 기다린다면 `0`. |
| `STREAM_STALE_AFTER` | `45s` | 이 시간 동안 하트비트가 없는 스트리밍 메시지는 죽은 것으로 보고 중단 처리합니다. 최소 3초. |

## 생성 한도

| 변수 | 기본값 | 설명 |
|---|---|---|
| `CONVERSATION_MAX_BYTES` | `8MiB` | 대화가 이보다 커지는 턴은 413으로 거절합니다. 64KiB~1GiB. |
| `MAX_CONCURRENT_STREAMS` | `4` | 프로세스당 동시 생성 수. 넘으면 429. |
| `MAX_OUTPUT_BYTES` | `2MiB` | 답 하나가 이보다 길면 잘라서 안내와 함께 저장합니다. |
| `UPSTREAM_IDLE_TIMEOUT` | `180s` | 프로바이더가 답을 시작한 뒤 이 시간 동안 아무것도 보내지 않으면 중단합니다. |
| `GENERATION_TIMEOUT` | `30m` | 생성 한 번의 최대 시간. |
| `TURN_MAX_BYTES` | `4MiB` | 턴 하나가 메모리에 쌓는 상태의 상한. |
| `BIG_BUFFER_BYTES` | `96MiB` | 큰 메모리 버퍼(인라인 첨부, 도구 결과)에 쓰는 프로세스 전체 예산. |

기본값은 메모리 약 320MiB, `GOMEMLIMIT=256MiB`인 컨테이너에 맞춰져 있습니다.

## 인증

| 변수 | 기본값 | 설명 |
|---|---|---|
| `AUTH_HEADER` | `X-Auth-Request-Email` | 인증 프록시가 넣는, 로그인한 이메일이 담긴 헤더. 프록시별 헤더는 README를 보세요. |
| `ALLOWED_EMAILS` | | 허용 이메일 목록(쉼표 구분, 대소문자 무시). 인증을 끄지 않으면 필수. |
| `AUTH_DISABLED` | `false` | 헤더 없이 모든 요청을 받습니다. 개발 전용. |

## 프로바이더

| 변수 | 기본값 | 설명 |
|---|---|---|
| `MOCK_PROVIDER` | `false` | mock 프로바이더 사용. |
| `ANTHROPIC_API_KEY` | | `anthropic`을 켭니다. |
| `ANTHROPIC_MAX_TOKENS` | 모델별 | Claude의 `max_tokens`. |
| `GEMINI_API_KEY` | | `google-aistudio`를 켭니다. |
| `GOOGLE_MAX_TOKENS` | 모델 기본값 | Gemini의 `maxOutputTokens`. 생각하는 모델은 추론에도 출력 토큰을 쓰므로 너무 낮게 잡지 마세요. |
| `AGENT_PLATFORM_AUTH` | `auto` | `google-agent-platform`의 인증 방식 `auto`, `apikey`, `adc`. `auto`는 API 키를 먼저 씁니다. |
| `AGENT_PLATFORM_API_KEY` | | express mode API 키. |
| `AGENT_PLATFORM_PROJECT` | | ADC 방식의 Google Cloud 프로젝트. |
| `AGENT_PLATFORM_LOCATION` | `global` | ADC 방식의 리전. |
| `GOOGLE_APPLICATION_CREDENTIALS` | | 표준 ADC 서비스 계정 파일(역할 `roles/aiplatform.user`). `gcloud auth application-default login`과 GCE/GKE 메타데이터 서버도 됩니다. |
| `OPENAI_API_KEY` | | 공식 Responses API인 `openai`를 켭니다(소유자 전용). |
| `OPENAI_MAX_TOKENS` | 프로바이더 기본값 | OpenAI의 `max_output_tokens`(추론 토큰 포함). |
| `OPENAI_COMPAT_ENDPOINTS` | | `{name, base_url, models?, vision_models?, api_key? 또는 api_key_env?}`의 JSON 배열. 항목마다 `openai-compat-<name>` 프로바이더가 생깁니다. `name`은 `[A-Za-z0-9._-]` 1~40자. `base_url`에는 자격 증명, 쿼리, 프래그먼트를 넣을 수 없습니다. `vision_models`는 정확히 같거나 끝의 `*`로 접두어가 맞는 모델입니다. |
| `DEFAULT_MODEL` | 첫 프로바이더의 추천 모델 | 새 대화의 모델, `provider:model`. |
| `TITLE_MODEL` | 가장 저렴한 클라우드 모델 | 자동 제목용 모델, `provider:model` 또는 `off`. |

`VERTEX_PROJECT`, `VERTEX_LOCATION`, `VERTEX_API_KEY`, `VERTEX_AUTH`는
`AGENT_PLATFORM_*`의 예전 이름으로 계속 받습니다. SDK가 읽는
`ANTHROPIC_BASE_URL`, `GOOGLE_GEMINI_BASE_URL`, `GOOGLE_VERTEX_BASE_URL`은
프록시를 거쳐 테스트할 때 쓸 수 있습니다.

자격 증명을 불러오지 못한 프로바이더는 로그를 남기고 꺼지며, 서버는 그대로
시작합니다.

## 첨부

`S3_ENDPOINT`, `S3_BUCKET`, `S3_ACCESS_KEY_ID`, `S3_SECRET_ACCESS_KEY`가 모두
있어야 첨부가 켜집니다. 버킷은 미리 있어야 하며 서버가 만들지 않고, 백그라운드에서
다시 확인합니다. 저장소가 없으면 화면에서 첨부 버튼이 숨겨집니다.

| 변수 | 기본값 | 설명 |
|---|---|---|
| `S3_ENDPOINT` | | `http(s)://host[:port]`. path-style 주소를 씁니다. |
| `S3_BUCKET` | | 버킷 이름. |
| `S3_REGION` | `us-east-1` | 리전. |
| `S3_ACCESS_KEY_ID`, `S3_SECRET_ACCESS_KEY` | | 자격 증명. 필요한 권한: ListBucket, GetBucketLocation, GetObject, PutObject, DeleteObject. |
| `ATTACH_IMAGE_MAX_BYTES` | `10MiB` | 이미지 하나(PNG, JPEG, WebP, GIF). |
| `ATTACH_PDF_MAX_BYTES` | `32MiB` | PDF 하나. |
| `ATTACH_TEXT_MAX_BYTES` | `2MiB` | 텍스트·소스 파일 하나. |
| `ATTACH_FILE_MAX_BYTES` | `32MiB` | 오피스 파일 하나(xlsx, xls, docx, pptx. 코드 실행에서만 씀) 또는 오디오·동영상 파일 하나(추가로 32 MiB 제한). |
| `ATTACH_TEXT_REQUEST_MAX_BYTES` | `3MiB` | 요청 하나에 넣는 텍스트 문서 합계. |
| `ATTACH_TEXT_CONTEXT_MAX_BYTES` | `256KiB` | Claude 코드 실행에서 이보다 큰 텍스트 파일은 컨테이너에만 넣습니다. |
| `ATTACH_MAX_PER_MESSAGE` | `10` | 메시지당 첨부 수(1~100). |
| `ATTACH_MESSAGE_MAX_BYTES` | `64MiB` | 메시지당 첨부 합계. |
| `ATTACH_QUOTA_BYTES` | `5GiB` | 전체 저장 한도. |
| `ATTACH_UNBOUND_TTL` | `24h` | 메시지로 보내지 않은 업로드는 이 시간 뒤 지웁니다. |
| `ATTACH_GC_INTERVAL` | `10m` | 보내지 않은 업로드를 정리하는 주기. |
| `ATTACH_DELETE_INTERVAL` | `1m` | 대기 중인 객체 삭제를 실행하는 주기. |

## 도구

| 변수 | 기본값 | 설명 |
|---|---|---|
| `WEB_SEARCH_MAX_USES` | `5` | 답 하나당 Claude 웹 검색 횟수(1~50). |
| `WEB_FETCH_MAX_USES` | `3` | 답 하나당 Claude 페이지 읽기 횟수(1~50). |
| `PAUSE_TURN_MAX` | `5` | 서버 쪽 도구 루프가 멈췄다 이어질 수 있는 횟수(1~50). |
| `FINALIZE_TIMEOUT` | `60s` | 모델이 끝난 뒤 코드 실행이 만든 파일을 기다리는 시간. |
| `GENERATED_FILE_MAX_BYTES` | `32MiB` | 생성 파일 하나. |
| `GENERATED_TURN_MAX_BYTES` | `64MiB` | 턴 하나의 생성 파일 합계. |

## 커넥터(MCP)

| 변수 | 기본값 | 설명 |
|---|---|---|
| `MCP_ENCRYPTION_KEY` | | 32바이트, hex 또는 base64(`openssl rand -base64 32`). 커넥터 OAuth 토큰과 헤더를 암호화합니다. 없으면 자격 증명이 필요 없는 서버만 추가할 수 있습니다. |
| `MCP_PRIVATE_CIDRS` | | 커넥터가 접속해도 되는 사설·루프백 대역(쉼표 구분). 기본은 공인 주소만 허용하고, 링크 로컬과 메타데이터 주소는 항상 막습니다. |

## 공유 링크

공유 링크는 기본으로 꺼져 있습니다. 켜기 전에
[share-links-design.md](share-links-design.md)와
[deployment.md](deployment.md#공유-링크-켜기)를 읽으세요.

| 변수 | 기본값 | 설명 |
|---|---|---|
| `SHARE_LINKS` | `false` | 게스트 공유 링크 사용. |
| `SHARE_DEV` | `false` | 게이트웨이 없는 로컬 개발용. `AUTH_DISABLED=true`가 필요합니다. |
| `ROUTE_HEADER` | `X-AI-Chat-Route` | 모든 게이트웨이 규칙이 넣는 경로 표식 헤더(`owner` 또는 `public`). |
| `ROUTE_HEADER_REQUIRED` | `false` | 소유자 경로는 표식이 정확히 `owner`여야 합니다. |
| `PRIVACY_FILE` | | 내장 안내 대신 `/privacy`로 서빙할 HTML 파일. 시작할 때 한 번 읽으며, 없거나 비어 있으면 서버가 시작하지 않습니다. |
| `TRUSTED_PROXIES` | | 리버스 프록시의 CIDR이나 주소. 여기서 온 연결에서만 `X-Forwarded-For`의 가장 오른쪽 값을 클라이언트 IP로 씁니다. IPv4 /16, IPv6 /32보다 넓을 수 없습니다. |
| `SHARE_MAX_CONCURRENT_STREAMS` | `2` | 게스트 동시 생성 수. `MAX_CONCURRENT_STREAMS`보다 작아야 합니다. |
| `SHARE_ATTACH_QUOTA_BYTES` | `1GiB` | 게스트 전체 저장 한도. `ATTACH_QUOTA_BYTES` 이하. |
| `SHARE_CONVERSATION_MAX_BYTES` | `1MiB` | 게스트 대화 크기 한도. |
| `SHARE_IPV6_PREFIX` | `64` | 속도 제한에서 한 클라이언트로 보는 IPv6 접두어 길이(32~128). |
| `SHARE_SESSION_TTL` | `720h` | 게스트 세션 수명. |
| `SHARE_RETENTION` | `720h` | 삭제한 링크의 데이터를 지우기 전까지 보관하는 시간. 최소 1시간. |

`SHARE_LINKS=true`이고 `SHARE_DEV=false`이면 `AUTH_DISABLED=false`,
`ROUTE_HEADER_REQUIRED=true`, `TRUSTED_PROXIES`가 모두 갖춰져야 서버가 시작합니다.

## 앱 로그인

| 변수 | 기본값 | 설명 |
|---|---|---|
| `APP_GOOGLE_CLIENT_IDS` | | Google ID 토큰을 받을 OAuth 웹 클라이언트 ID(`....apps.googleusercontent.com`, 쉼표 구분). 비우면 앱 로그인이 꺼집니다. `SHARE_LINKS=true`가 필요합니다. |
| `APP_DEVICE_TTL` | `4320h` | 기기 자격의 수명(180일). 쓸 때마다 연장됩니다. 최소 48시간. |

## 명령줄 플래그

- `cmd/server`: `-env-file`(기본 `.env`).
- `cmd/devdb`: `-port`(기본 `54329`), `-dir`(기본 `.devdb`).
