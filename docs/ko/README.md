# ai-chat

[English](../../README.md) | 한국어

> **AI가 작성했습니다.** 이 저장소의 코드, 테스트, 문서는 모두 AI 코딩
> 에이전트가 작성했습니다. 관리자는 방향을 정했을 뿐 코드를 직접 쓰지
> 않았습니다. 이 점을 감안해 직접 읽고 테스트한 뒤 사용하세요.

claude.ai를 닮은, 직접 운영하는 1인용 웹 AI 채팅입니다. Go 정적 바이너리
하나(표준 라이브러리 `net/http`)가 Svelte 5 단일 페이지 앱을 서빙하고, 모든
데이터는 PostgreSQL에 저장합니다.

> 웹 화면은 현재 한국어만 지원합니다. 서버, API, 로그는 영어입니다.

## 기능

- **여러 프로바이더를 한 화면에서:** Anthropic Claude, Google Gemini(AI Studio
  또는 Gemini Enterprise Agent Platform / 구 Vertex AI), 공식 OpenAI Responses API, OpenAI 호환 서버
  여러 개(Ollama, llama.cpp, LM Studio, vLLM 등), 개발용 mock 프로바이더.
- **연결이 끊겨도 이어지는 스트리밍:** 답은 서버에서 생성되며 스트리밍 중에도
  저장됩니다. 탭을 닫거나 네트워크가 끊겨도 답이 멈추거나 사라지지 않습니다.
  중지, 다시 생성, 마지막 메시지 수정을 지원합니다.
- **첨부:** 이미지, PDF, 텍스트·소스 파일, 오피스 파일(xlsx/xls/docx/pptx,
  코드 실행용). S3 호환 저장소에 보관합니다.
- **생각 표시와 effort:** 대화별로 고르며, 모델마다 맞는 설정으로 바꿔
  보냅니다.
- **웹 검색과 코드 실행:** Claude 웹 검색·페이지 읽기·코드 실행, Gemini Google
  검색 grounding·코드 실행. 코드 실행이 만든 파일은 첨부로 남습니다.
- **MCP 커넥터:** 원격 MCP 서버 연결(Streamable HTTP 또는 SSE, PKCE와 동적
  클라이언트 등록을 쓰는 OAuth 2.1). 도구는 필요할 때 불러오고, 읽기 전용이
  아닌 도구는 실행 전에 허락을 받습니다.
- **공유 링크(선택):** 비밀 링크로 다른 사람이 대화하게 합니다. 링크마다
  모델, 기능, 턴, 토큰, 도구 사용, 저장 공간, "크레딧"에 하드 상한을 둡니다.
- **앱 로그인(선택):** 함께 쓰는 모바일 앱이 Google 계정으로 로그인할 수
  있습니다. 앱 사용자는 공유 링크로 관리합니다.
- 자동 제목, 대화별 시스템 프롬프트, 마크다운·KaTeX·코드 렌더링, 대화 검색,
  마크다운 내보내기, 라이트·다크 테마.

## 구성

```
브라우저 ──> 리버스 프록시 + OAuth 프록시 ──> ai-chat (Go, SPA 포함) ──> PostgreSQL
            (X-Auth-Request-Email 설정)          │                    └─> S3 호환 저장소 (선택)
                                                 └─> Anthropic / Google / OpenAI / OpenAI 호환 API
```

ai-chat에는 **자체 로그인이 없습니다.** 앞단 인증 프록시(예: Traefik이나 nginx
뒤의 oauth2-proxy)가 넣어 주는 이메일 헤더를 믿고, `ALLOWED_EMAILS`에 있는
주소만 받습니다. 외부에 열기 전에 [인증](#인증)을 꼭 읽으세요.

자세한 문서:

- [architecture.md](architecture.md): 설계 결정과 불변식
- [configuration.md](configuration.md): 모든 환경 변수
- [deployment.md](deployment.md): 운영 환경 배포
- [multimodal-design.md](multimodal-design.md): 첨부, 생각 표시, 도구, 코드 실행
- [share-links-design.md](share-links-design.md): 공유 링크와 보안 모델

## 요구 사항

- Go 1.27 이상
- Node.js 22 이상과 npm(웹 앱 빌드용)
- PostgreSQL 13 이상(개발 중에는 `make devdb`가 임시 DB를 띄웁니다)

## 빠른 시작(개발)

```sh
cp .env.example .env     # 필요하면 수정. .env는 절대 커밋하지 마세요
make devdb               # 터미널 1: 내장 PostgreSQL, :54329 (데이터는 .devdb/)
make dev                 # 터미널 2: Go API :8080 (mock, 인증 끔) + Vite :5173
```

http://localhost:5173 을 엽니다. Vite가 `/api`를 Go 서버로 넘깁니다.

`make devdb`는 처음 실행할 때 PostgreSQL 바이너리를 내려받습니다
(`~/.embedded-postgres-go`에 캐시). 이미 PostgreSQL이 있으면 `.env`에
`DATABASE_URL`을 넣으면 됩니다.

실제 모델을 쓰려면 `.env`에 `ANTHROPIC_API_KEY`, `GEMINI_API_KEY`,
`OPENAI_COMPAT_ENDPOINTS` 중 하나를 넣으세요.

mock 프로바이더는 마크다운 답을 단어 단위로 흘려보냅니다. 메시지에 `[error]`,
`[long]`, `[short]`, `[wide]`, `[huge]`, `[think]`를 넣으면 동작이 바뀌고,
커넥터를 켠 대화에서는 `[mcp:search 검색어]`와
`[mcp:call 커넥터 도구 {"json":"입력"}]`이 실제 커넥터 도구를 부릅니다.

## 빌드와 실행

```sh
make build               # web/dist를 빌드해 포함한 bin/ai-chat 생성
./bin/ai-chat            # 작업 디렉터리에 .env가 있으면 읽음
```

바이너리는 정적(`CGO_ENABLED=0`)이며 PostgreSQL 말고는 필요한 것이 없습니다.
운영 최소 설정 예:

```sh
DATABASE_URL=postgres://aichat@db.example.com:5432/aichat
ALLOWED_EMAILS=you@example.com
ANTHROPIC_API_KEY=...            # 또는 GEMINI_API_KEY, OPENAI_COMPAT_ENDPOINTS
```

컨테이너 이미지는 [ko](https://ko.build)로 만들 수 있습니다(`.ko.yaml`은
distroless 베이스를 씁니다).

```sh
cd web && npm ci && npm run build && cd ..
KO_DOCKER_REPO=registry.example.com/ai-chat ko build ./cmd/server --bare
```

DB 마이그레이션은 바이너리에 포함되어 시작할 때 자동으로 적용됩니다. 데이터베이스와
역할(role)은 앱이 만들지 않습니다.

## 설정

설정은 환경 변수로 읽습니다(선택적으로 `.env` 파일도 읽으며, 실제 환경 변수가
우선합니다). 주요 항목:

| 변수 | 용도 |
|---|---|
| `DATABASE_URL` | PostgreSQL 연결 문자열(필수) |
| `LISTEN_ADDR` | 리슨 주소, 기본 `:8080` |
| `AUTH_HEADER` | 로그인한 이메일이 담긴 헤더, 기본 `X-Auth-Request-Email` |
| `ALLOWED_EMAILS` | 허용 이메일 목록(쉼표 구분) |
| `AUTH_DISABLED` | `true`면 인증 끔(로컬 개발 전용) |
| `ANTHROPIC_API_KEY` | Claude 사용 |
| `GEMINI_API_KEY` | AI Studio로 Gemini 사용 |
| `AGENT_PLATFORM_*` | Agent Platform으로 Gemini 사용(API 키 또는 ADC) |
| `OPENAI_API_KEY` | 공식 OpenAI Responses API 사용 |
| `OPENAI_COMPAT_ENDPOINTS` | OpenAI 호환 서버 목록(JSON) |
| `DEFAULT_MODEL`, `TITLE_MODEL` | 새 대화·자동 제목에 쓸 `provider:model` |
| `S3_*` | 첨부용 오브젝트 저장소(선택) |
| `MCP_ENCRYPTION_KEY` | 커넥터 자격 증명 암호화 키(선택) |
| `SHARE_LINKS` | 게스트 공유 링크 사용(기본 꺼짐) |

전체 목록과 기본값·한도는 [configuration.md](configuration.md), 주석이 달린
예시는 [.env.example](../../.env.example)을 보세요.

### 프로바이더

설정된 프로바이더만 켜지며 이 순서로 보입니다: `anthropic`,
`google-aistudio`, `google-agent-platform`, `openai`, `openai-compat-<name>`(설정 순서),
`mock`.

- **Anthropic:** Models API에서 모델 목록을 가져옵니다(캐시, 실패 시 정적 목록).
  요약된 adaptive thinking, effort, 모델이 지원하면 fast 모드, 웹 검색·페이지
  읽기, 코드 실행, Files API를 지원합니다.
- **Google AI Studio:** Gemini API에 `google.golang.org/genai`로 붙습니다.
  파일은 Gemini Files API로 보내며 Google 검색 grounding, 코드 실행, 생각
  표시를 지원합니다.
- **Gemini Enterprise Agent Platform(구 Vertex AI):** API 키(express mode,
  `AGENT_PLATFORM_API_KEY`) 또는 Application Default Credentials
  (`AGENT_PLATFORM_PROJECT`, `AGENT_PLATFORM_LOCATION`). 예전 `VERTEX_*`
  변수도 별칭으로 받습니다.
- **OpenAI:** `OPENAI_API_KEY`로 공식 Responses API를 사용합니다.
  모델 목록에서 선택하거나 `DEFAULT_MODEL=openai:gpt-6.3-astra`로 설정할 수 있습니다.
  모델별 지원 기능을 구분하며 게스트 사용량 제한을 검증하기 전에는 소유자만
  사용할 수 있습니다. 기존 호환 서버 설정과 대화는 그대로 유지됩니다.
- **OpenAI 호환:** `/chat/completions` 스트리밍을 직접 구현한 작은 클라이언트입니다.

  ```sh
  OPENAI_COMPAT_ENDPOINTS='[{"name":"ollama","base_url":"http://localhost:11434/v1","models":["qwen2.5:7b"],"vision_models":["llava*"]},
    {"name":"vllm","base_url":"https://vllm.example.com/v1","api_key_env":"VLLM_API_KEY"}]'
  DEFAULT_MODEL=openai-compat-ollama:qwen2.5:7b
  ```

  키가 다른 호스트로 새지 않도록 리다이렉트는 따라가지 않고, 오류와 로그에서
  키를 가립니다.

### 커넥터(MCP)

화면의 **커넥터**에서 원격 MCP 서버를 추가하고 대화별로 켭니다. 원격 서버만
지원합니다(Streamable HTTP, 안 되면 HTTP+SSE). stdio 서버, resources, prompts는
지원하지 않습니다.

- 모델에는 `mcp_search_tools`와 `mcp_call_tool` 두 도구만 보입니다. 도구 목록은
  필요할 때 가져와 1시간 캐시하므로 커넥터가 많아도 요청이 커지지 않습니다.
- 커넥터와 도구마다 자동·허용·확인·사용 안 함을 고릅니다. "자동"은 스스로 읽기
  전용이라고 밝힌 도구만 바로 실행하고 나머지는 확인합니다.
- OAuth 2.1(메타데이터 탐색, PKCE, 동적 클라이언트 등록, 갱신)과 고정 헤더를
  지원합니다. 동적 등록이 없는 서비스에는 `https://<내 주소>/connectors/callback`을
  리디렉션 주소로 등록하세요.
- 자격 증명은 `MCP_ENCRYPTION_KEY`로 AES-256-GCM 암호화해 저장합니다.
- 나가는 연결은 DNS 해석 뒤 실제 주소를 검사해 공인 주소와
  `MCP_PRIVATE_CIDRS` 대역만 허용합니다.

## 인증

서버는 앞단 프록시가 넣은 이메일 헤더를 믿습니다. **프록시는 매 요청마다 이
헤더를 덮어써야 하고**, 앱 포트는 프록시만 접근할 수 있어야 합니다. 같은 헤더가
두 번 오면 401로 거부합니다.

| 앞단 구성 | 앱에 오는 헤더 | `AUTH_HEADER` |
|---|---|---|
| Traefik ForwardAuth -> oauth2-proxy(`--set-xauthrequest`, `authResponseHeaders: X-Auth-Request-Email`) | `X-Auth-Request-Email` | `X-Auth-Request-Email`(기본값) |
| nginx `auth_request` / ingress-nginx `auth-url` + oauth2-proxy(`--set-xauthrequest`) | `X-Auth-Request-Email` | `X-Auth-Request-Email` |
| oauth2-proxy가 업스트림 리버스 프록시(`--upstream=...`, `--pass-user-headers`) | `X-Forwarded-Email` | `X-Forwarded-Email` |

마지막 구성에서 oauth2-proxy는 `X-Forwarded-Email`만 덮어쓰고, 클라이언트가 보낸
`X-Auth-Request-Email`은 그대로 통과합니다. 기본값을 쓰면 누구나 헤더를 꾸밀 수
있으니 반드시 `AUTH_HEADER=X-Forwarded-Email`로 바꾸세요.

그 밖의 보호 장치:

- **CSRF:** `/api`의 변경 요청은 `Content-Type: application/json`이어야 하고
  (업로드는 대신 `X-AI-Chat-Upload: 1`), `Sec-Fetch-Site`가 있으면
  `same-origin`이나 `none`이어야 합니다.
- **CSP:** 인라인 스크립트가 없습니다. 첨부는 `nosniff`와 샌드박스 CSP로 서빙하고,
  매직 바이트로 확인한 래스터 이미지만 인라인으로 보입니다.
- **모델 출력**은 DOMPurify로 정화하고, 원격 이미지는 자동으로 불러오지 않습니다.

### 주의할 점

- 웹 검색, 페이지 읽기, 커넥터는 모델이 읽은 내용에 따라 행동하게 합니다. 악의적인
  페이지나 도구 결과가 대화 내용을 빼내도록 모델을 유도할 수 있습니다. 필요할 때만
  켜고, 쓰기 도구는 "확인"으로 두세요.
- **시스템 프롬프트에 비밀을 넣지 마세요.** 도구와 프롬프트 인젝션으로 빼낼 수
  있으며, 공유 링크의 숨겨진 시스템 프롬프트도 마찬가지입니다.
- 공유 링크의 토큰 상한은 금액 상한이 아닙니다. 프로바이더 요금을 직접 확인하세요.

## 테스트

```sh
make test                # go vet(모든 빌드 태그) + -race 단위 테스트
make test-integration    # 내장 PostgreSQL로 DB·공유 링크 HTTP 통합 테스트
make check               # svelte-check
make test-web            # vitest
make test-live           # 실제 API 스모크 테스트. 키가 없는 프로바이더는 건너뜀
```

통합 테스트는 내장 PostgreSQL을 쓰고, `TEST_DATABASE_URL`이 있으면 그 DB를
씁니다. 테이블을 TRUNCATE하므로 버려도 되는 DB만 지정하세요. 프로바이더 어댑터는
각 벤더의 SSE 형식을 흉내 낸 `httptest` 서버로 테스트하므로 키가 필요 없습니다.
live 테스트는 `.env`를 읽고 토큰이 조금 듭니다. 쓰는 변수는 Makefile의
`test-live` 항목을 보세요.

## 디렉터리 구조

```
cmd/server          HTTP 서버
cmd/devdb           개발용 임시 내장 PostgreSQL
internal/api        HTTP 핸들러, 스트리밍, 첨부, 공유 링크
internal/auth       프록시 헤더 인증
internal/blob       S3 호환 저장소와 파일 형식 검사
internal/config     설정 읽기와 검증
internal/db         PostgreSQL 접근과 내장 마이그레이션
internal/googleid   Google ID 토큰 검증(앱 로그인)
internal/mcp        MCP 클라이언트, OAuth, SSRF 방어
internal/provider   프로바이더 인터페이스와 어댑터(anthropic, google, openai, openaicompat, mock)
internal/share      공유 링크 정책, 한도, 크레딧
web                 Svelte 5 + Vite + Tailwind SPA (go:embed로 포함)
```

## 라이선스

[MIT](../../LICENSE)
