# 아키텍처

[English](../architecture.md) | 한국어

ai-chat은 소유자 한 명이 자기 인프라에서 운영하는 웹 AI 채팅입니다. 이 문서는
코드가 기대고 있는 결정을 정리합니다.

## 사용자와 인증

- 소유자 한 명(또는 허용한 이메일 몇 개)만 씁니다. 사용자 테이블도 로그인 화면도
  없습니다.
- 인증은 앞단 OAuth 프록시(예: Traefik ForwardAuth나 nginx `auth_request` 뒤의
  oauth2-proxy)에 맡깁니다. 앱은 프록시가 넣은 이메일 헤더(`AUTH_HEADER`, 기본
  `X-Auth-Request-Email`)를 `ALLOWED_EMAILS`와 비교해 다르면 403을 돌려줍니다.
  헤더가 두 번 이상 오면 401입니다. 프록시는 매 요청마다 이 헤더를 덮어써야 합니다.
- 로컬 개발에서는 `AUTH_DISABLED=true`로 인증을 끕니다.
- 게스트는 공유 링크로만 들어오며, 소유자 인증을 전혀 보지 않는 별도 요청 체인을
  탑니다([share-links-design.md](share-links-design.md)).

## 스택

메모리를 적게 쓰고 배포를 단순하게 하는 쪽으로 골랐습니다.

- **백엔드:** Go, 표준 `net/http` 패턴 라우팅, 프레임워크 없음. 정적 바이너리 하나.
- **프론트엔드:** Svelte 5 + Vite SPA, Tailwind CSS 4. 빌드 결과는 `go:embed`로
  바이너리에 들어갑니다. 인라인 스크립트가 없어 엄격한 CSP를 쓸 수 있습니다.
- **데이터베이스:** `pgx/v5`와 `pgxpool`로 PostgreSQL에 접근하며 ORM은 없습니다.
  마이그레이션은 바이너리에 포함된 SQL을 시작할 때 세션 advisory lock 아래에서
  하나씩 트랜잭션으로 적용합니다. 스키마 변경은 추가만 하므로 롤링 업데이트 중에
  옛 버전과 새 버전이 함께 돌아도 됩니다.
- **스트리밍:** Server-Sent Events.
- **첨부:** S3 호환 오브젝트 저장소(path-style). 메타데이터는 `attachments`,
  `message_attachments`에 두고, 삭제는 `blob_deletions` 큐로 처리합니다. 저장소를
  설정하지 않으면 첨부 기능만 꺼집니다.

## 프로바이더

프로바이더는 하나의 인터페이스(`internal/provider`) 뒤에 있으며, 설정한 것만
켜집니다.

- `anthropic`: 공식 `anthropic-sdk-go`.
- `google-aistudio`: Gemini API용 `google.golang.org/genai`.
- `google-agent-platform`: Gemini Enterprise Agent Platform(구 Vertex AI). 같은
  SDK의 Vertex 백엔드, API 키(express mode) 또는 Application Default Credentials.
- `openai`: 공식 OpenAI Responses API. 게스트 공유 링크는 입력 토큰을 정확하게
  계산하고 텍스트 및 텍스트 첨부만 지원합니다.
- `openai-compat-<name>`: OpenAI 호환 서버용 자체 클라이언트. 여러 개 등록 가능.
- `mock`: 개발·테스트용 가짜 스트리밍.

## 생성은 클라이언트 연결과 분리

- 턴의 context는 HTTP 요청에서 떼어 냅니다. 클라이언트가 끊기거나 읽지 않아도 생성은
  끝까지 이어져 저장되고, 그 클라이언트로 보낼 이벤트만 버립니다. 다시 돌아온
  클라이언트는 대화를 읽고 스트리밍 중인 메시지를 폴링합니다.
- 중지는 명시적으로 `POST /api/conversations/{id}/stop`으로 합니다.
- assistant 메시지는 스트리밍 중에도(약 1초마다) `streaming` 상태로 저장되고, 끝나면
  `complete`, `interrupted`, `error` 중 하나가 됩니다.
- 동시성은 DB 리스로 다룹니다. 턴을 시작할 때 대화 행을 잠그고, 하트비트가
  `STREAM_STALE_AFTER`보다 최신인 다른 스트리밍 메시지가 있으면 409입니다. 오래된
  스트리밍 행은 주기적 스윕, 대화 조회, 턴 시작 때 `interrupted`로 바뀝니다. 그래서
  크래시 뒤에도 복구되고, 롤아웃 중 인스턴스가 둘이어도 안전합니다.
- 다시 생성과 수정은 교체되는 메시지를 지우지 않고 숨깁니다. 새 답이 실패하면 예전
  메시지를 되살리고, 성공하면 마지막 쓰기에서 숨긴 메시지를 지웁니다.
- SIGTERM을 받으면 readiness를 실패로 바꾸고, 진행 중인 생성을 `SHUTDOWN_TIMEOUT`까지
  기다린 뒤 나머지는 멈춰 interrupted로 저장합니다.

## 상태 확인과 운영

- `/healthz`는 liveness·startup용, `/readyz`는 종료가 시작된 뒤에만 503입니다.
  DB 장애는 readiness를 실패시키지 않고 30초마다 로그로 남겨, 잠깐의 끊김으로 하나뿐인
  인스턴스가 서비스에서 빠지지 않게 합니다.
- 모든 응답에 `X-Request-Id`가 붙고 같은 id가 구조화(slog) 로그에 남습니다. 턴마다
  요약 로그 한 줄을 씁니다.
- 비밀값은 환경 변수(개발에서는 로컬 `.env`)로 받으며 로그나 API 응답에 남기지 않습니다.

운영 배포는 [deployment.md](deployment.md)를 보세요.

## 데이터 모델

스키마는 [`internal/db/migrations`](../../internal/db/migrations/)의 마이그레이션
파일들이며, 시작할 때 순서대로 적용됩니다.
