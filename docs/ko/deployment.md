# 배포

[English](../deployment.md) | 한국어

ai-chat을 운영 환경에서 돌리는 방법입니다. 예시는 Kubernetes를 쓰지만 앱이
Kubernetes에 의존하지는 않습니다. 인증 리버스 프록시 뒤에서 바이너리 하나를
돌릴 수 있으면 어디서든 됩니다.

## 준비물

- PostgreSQL 13 이상과 앱용 데이터베이스·역할. 앱은 이것들을 만들지 않고, 자기
  데이터베이스 안에 테이블만 만듭니다.
- 사용자 이메일을 헤더로 넣어 주는 인증 리버스 프록시([인증](README.md#인증)).
- 선택: 첨부용 S3 호환 버킷(MinIO, RustFS, Garage, AWS S3 등). 미리 만들어 두세요.
- 선택: Anthropic·Google·OpenAI API 키 또는 OpenAI 호환 서버.

## 미리 빌드된 이미지

`main`에 푸시한 커밋이 CI를 통과하면 linux/amd64·arm64 이미지를 게시합니다.

- `main`: `ghcr.io/lazyig/ai-chat:latest`, `:<짧은 커밋>`
- `v*` 태그: `ghcr.io/lazyig/ai-chat:<태그>`

운영에서는 digest로 고정하세요.

## 이미지 빌드

`.ko.yaml`은 [ko](https://ko.build)로 `./cmd/server`를 distroless non-root 베이스
위에 빌드합니다. 웹 앱이 바이너리에 들어가므로 먼저 빌드하세요.

```sh
cd web && npm ci && npm run build && cd ..
KO_DOCKER_REPO=registry.example.com/ai-chat \
  ko build ./cmd/server --bare --platform linux/amd64,linux/arm64
```

정적 바이너리를 만드는 다른 방법(`make build`)도 됩니다.

## 실행 설정

- **레플리카:** 하나면 충분합니다. 스트리밍 리스와 추가형 마이그레이션 덕분에
  `maxSurge: 1`, `maxUnavailable: 0` 롤링 업데이트가 안전합니다.
- **프로브:** liveness·startup은 `/healthz`, readiness는 `/readyz`.
- **종료:** SIGTERM을 받으면 readiness가 실패로 바뀌고, 진행 중인 생성은
  `SHUTDOWN_TIMEOUT`(기본 60초)까지 끝낼 시간을 받습니다. 코드 실행이 만든 파일
  저장은 그 기한 20초 전에 취소됩니다. 종료 유예 시간은 preStop sleep +
  `SHUTDOWN_TIMEOUT` + 약 10초보다 길게 잡으세요.
- **메모리:** 기본 한도는 컨테이너 메모리 약 320MiB, `GOMEMLIMIT=256MiB`에 맞춰져
  있습니다. 큰 입력을 실제로 막는 것은 바이트 예산(`TURN_MAX_BYTES`,
  `BIG_BUFFER_BYTES`)입니다.
- **네트워크:** 앱 포트는 프록시만 접근하게 하세요(예: NetworkPolicy). 앱은 모델
  프로바이더, DB, 오브젝트 저장소, 그리고 커넥터로 추가한 MCP 서버로 나가는 연결이
  필요합니다.
- **프록시 타임아웃:** 답은 SSE로 몇 분씩 흘러나옵니다. 앱에 대한 응답 버퍼링을 끄고
  쓰기·유휴 타임아웃을 넉넉히(1시간이면 안전) 주세요. 요청 본문 크기 제한은 첨부
  크기를 허용해야 합니다.
- **비밀값:** API 키, DB 비밀번호, S3 자격 증명, `MCP_ENCRYPTION_KEY`는 플랫폼의
  비밀 관리 기능으로 넘기세요. `DATABASE_URL`에 비밀번호가 없으면 표준
  `PGPASSWORD` 변수를 씁니다.

## 업그레이드와 롤백

마이그레이션은 추가형이고 시작할 때 자동으로 적용되므로, 업그레이드는 새 버전을
배포하기만 하면 됩니다.

롤백은 스키마가 허용하는 만큼만 안전합니다.

- 공유 링크 마이그레이션(`0008`)보다 오래된 버전은 게스트 데이터를 모르고, 소유자에게
  일반 대화처럼 보일 수 있습니다.
- 크레딧 마이그레이션(`0009`)보다 오래된 버전은 공유 링크의 크레딧 한도를 무시합니다.

이보다 앞으로 되돌리기 전에 공유 링크를 끄고 게스트 데이터를 지우세요.

## 공유 링크 켜기

공유 링크는 앱 일부를 외부에 여는 기능이라 기본으로 꺼져 있고, 위험한 설정이면
서버가 시작하지 않습니다. 이 순서로 켜세요. 단계마다 되돌릴 수 있습니다.

1. `SHARE_LINKS=false`로 배포합니다.
2. 앱 앞의 모든 게이트웨이 규칙이 경로 표식 헤더(`ROUTE_HEADER`, 기본
   `X-AI-Chat-Route`)를 클라이언트 값과 상관없이 덮어쓰게 합니다. 인증하는 경로는
   `owner`, 공개 경로는 `public`입니다.
3. `ROUTE_HEADER_REQUIRED=true`와 `TRUSTED_PROXIES`(리버스 프록시 주소)를 설정하고
   소유자 화면이 그대로 되는지 확인합니다.
4. 인증 프록시 없이 `/s/`, `/api/guest/`, 정적 파일로 가는 공개 경로를 추가합니다.
   이 경로는 신원 헤더를 지우고 표식을 `public`으로 넣어야 하며, 속도 제한을 두는 것이
   좋습니다.
5. `SHARE_LINKS=true`로 바꿉니다.

빨리 끌 때는 소유자 화면에서 공유를 끄고(진행 중인 게스트 생성도 멈춤), 그다음
`SHARE_LINKS=false`, 마지막으로 공개 경로를 지웁니다.

Traefik / Gateway API 기준 경로 구성 요약:

| 경로 | 인증 프록시 | 경로 표식 | 신원 헤더 |
|---|---|---|---|
| `/s/*`, `/api/guest/*`, 정적 파일 | 없음 | `public` | 지움 |
| 그 밖의 모든 경로 | 있음 | `owner` | 프록시가 설정 |

공개 인스턴스를 운영한다면 자신의 개인정보 처리방침 HTML 파일을 `PRIVACY_FILE`로
지정하세요(`/privacy`로 서빙). 예: ConfigMap을 마운트.

## 앱 로그인 켜기

앱 로그인은 함께 쓰는 Android 앱이 Google 계정으로 로그인하게 합니다. 공유 링크가
켜져 있어야 합니다.

1. Google Cloud에서 OAuth 동의 화면(범위 `openid`, `email`, `profile`), **웹**
   클라이언트, **Android** 클라이언트를 만듭니다.
2. 웹 클라이언트 ID를 `APP_GOOGLE_CLIENT_IDS`에 넣습니다. 토큰의 audience로
   검사합니다.
3. 소유자 화면에서 앱 사용자마다 공유 링크를 만들고 이메일 주소를 넣습니다.

서버는 `www.googleapis.com`에서 Google 공개 서명 키를 가져옵니다. 웹 앱은 사용자
에이전트가 `AIChatApp/<버전>`으로 끝나는 Android WebView를 알아보고,
`aichat-app://` 스킴으로 로그인을 앱에 넘깁니다.
