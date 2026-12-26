# 첨부, 생각 표시, 도구, 코드 실행

[English](../multimodal-design.md) | 한국어

일반 텍스트 밖의 모든 것을 ai-chat이 어떻게 다루는지 설명합니다. 첨부, 생각 표시와
effort, 웹 검색과 페이지 읽기, 코드 실행과 그것이 만든 파일입니다. 코드 주석에서는
멀티모달 설계라고 부릅니다.

## 첨부

### 형식과 한도

| 종류 | 형식 | 기본 한도 | 참고 |
|---|---|---|---|
| 이미지 | PNG, JPEG, WebP, GIF | 10MiB | 올리기 전에 브라우저에서 긴 변 2000px로 줄입니다(GIF는 첫 프레임 PNG). 서버는 이미지 헤더만 읽어 한 변 8000px, 2500만 화소를 넘지 않는지 보며 픽셀은 디코드하지 않습니다. |
| PDF | PDF | 32MiB | |
| 텍스트 | CSV, TSV, TXT, MD, JSON(L), XML, YAML, LOG, HTML, 소스 코드 | 2MiB | UTF-8, BOM 있는 UTF-8, BOM 있는 UTF-16만 받아 UTF-8로 바꿉니다. NUL 바이트나 다른 인코딩은 거부합니다. 항상 `text/plain`으로 서빙합니다. |
| 오피스 | XLSX, XLS, DOCX, PPTX | 32MiB | 코드 실행에서만 씁니다. OOXML은 중앙 디렉터리와 `[Content_Types].xml`을 읽어 확인합니다. |

메시지당 첨부는 10개, 합계 64MiB까지입니다. 저장소 전체에도 한도
(`ATTACH_QUOTA_BYTES`)가 있습니다. 모든 한도는 바꿀 수 있습니다
([configuration.md](configuration.md#첨부)).

### 업로드와 저장

- `POST /api/attachments?name=...`에 파일 원본을 본문으로, `Content-Length`,
  선언한 `Content-Type`, `X-AI-Chat-Upload: 1` 헤더와 함께 보냅니다. 이 헤더 때문에
  CORS preflight가 필요한데 서버는 응답하지 않으므로 다른 사이트에서는 올릴 수
  없습니다.
- 내용을 매직 바이트로 확인해 선언한 형식과 비교합니다. 형식이 다르거나, 빈
  파일이거나, 인코딩이 잘못됐거나, 너무 크면 `detail.reason`과 함께 거부합니다.
- 업로드는 크기에 비례한 기한 안에 끝나야 합니다.
- 객체는 S3 호환 버킷에 PUT 한 번(멀티파트 없음)으로 올리므로 파일이 커져도
  메모리 사용이 늘지 않습니다.
- 메시지로 보내지 않은 업로드는 `ATTACH_UNBOUND_TTL` 뒤에 정리합니다. 삭제는 큐를
  거쳐 재시도하며, 매주 버킷과 DB를 대조합니다.
- `GET /api/attachments/{id}`는 Range 요청을 지원하고 `nosniff`,
  `Content-Security-Policy: default-src 'none'; sandbox`,
  `Cross-Origin-Resource-Policy: same-origin`을 붙입니다. 확인된 래스터 이미지만
  화면에 바로 보이고 나머지는 다운로드입니다. 저장소에서 객체가 사라졌으면 410입니다.

### 모델에 첨부 보내기

모델마다 받을 수 있는 것을 알려 줍니다(`GET /api/models`의 `caps`). 히스토리를
만들 때 모델이 지원하는 것은 보내고, 나머지는 파일 이름과 이유를 적은 짧은 자리
표시자로 바꿉니다.

- **Claude:** Anthropic Files API(첨부·키별 캐시, 만료 직전 다시 업로드). 텍스트
  파일은 document 블록으로 보냅니다. 코드 실행을 켜면 코드 실행 컨테이너에도
  올리며, `ATTACH_TEXT_CONTEXT_MAX_BYTES`보다 큰 텍스트와 오피스 파일은
  컨테이너에만 넣습니다.
- **Gemini(AI Studio):** Gemini Files API로 올리고 파일이 활성화될 때까지
  기다립니다. 텍스트 파일은 텍스트 파트로 보내며, 코드 실행 샌드박스의 입력
  파일이 되기도 합니다.
- **Gemini(Agent Platform):** 요청당 한도 안에서 인라인으로 보냅니다.
- **OpenAI 호환:** `vision_models`에 있는 모델에만 이미지를 data URL로, 텍스트
  파일은 `<file name="...">` 텍스트 파트로 보냅니다. PDF는 보내지 않습니다.

요청당 예산이 미디어와 텍스트의 개수·크기를 제한하므로, 파일이 많은 오래된 대화도
프로바이더 한도를 넘지 않습니다. 이번 메시지의 파일은 조용히 빠지지 않습니다.
보낼 수 없으면 턴이 실패하거나 `notice` 이벤트로 알립니다.

## 생각 표시와 effort

둘 다 대화별 설정입니다.

- **생각 표시:** Claude는 요약된 adaptive thinking을, Gemini는 생각 요약을
  돌려줍니다. 생각 파트는 답이 시작되면 접힙니다. 이 설정이 꺼져 있으면 Claude에는
  thinking 파라미터를 보내지 않고 Gemini의 생각은 숨깁니다.
- **effort:** 앱의 `low`, `medium`, `high`, `max`를 Claude의
  `output_config.effort`, Gemini 3의 `thinkingLevel`, Gemini 2.5의
  `thinkingBudget`으로 바꿉니다. 모델이 다른 수준을 적용하면
  `notice{tools_effective}` 이벤트로 알립니다.
- 모델이 이 파라미터를 거부하면 파라미터 없이 한 번 다시 보내고, 그 결과를 1시간
  기억합니다.

## 웹 검색과 페이지 읽기

- **Claude:** 서버 쪽 `web_search`, `web_fetch` 도구. 답 하나당 횟수는
  `WEB_SEARCH_MAX_USES`, `WEB_FETCH_MAX_USES`로 제한합니다. 서버 쪽 도구 루프가
  `PAUSE_TURN_MAX`번 넘게 멈추면 안내와 함께 답을 끝냅니다.
- **Gemini:** 인용이 붙는 Google 검색 grounding. Google의 "검색 추천" HTML은
  `GET /api/messages/{id}/search-suggestion`에서 자체 CSP(스크립트 없음,
  same-origin 없음)로 서빙하고 sandbox iframe에 넣습니다.
- 화면에는 검색어와 출처 목록이 보입니다. 서버는 출처 URL을 직접 가져오지 않으므로
  SSRF 경로가 없고, 출처 링크는 `http`/`https`만 씁니다.
- 페이지 읽기는 모델이 믿을 수 없는 내용을 따라 행동하게 할 수 있으므로 따로 켜야
  합니다.

## 코드 실행

- **Claude:** 코드 실행 도구(bash와 파일 편집). 컨테이너는 같은 대화의 다음 턴에서
  다시 쓰고, 만료됐으면 새로 만듭니다.
- **Gemini:** `code_execution` 도구(Python).
- **OpenAI:** Responses API의 Code Interpreter 도구(Python).
- 실행 단계마다 stdout, stderr, 종료 코드가 담긴 코드 카드가 보입니다.
- 코드 실행이 만든 파일(Anthropic Files API, Gemini 인라인 이미지, OpenAI 컨테이너
  파일 인용)은 `generated` 첨부로 저장합니다. 샌드박스 링크는 원본 컨테이너 경로로
  해당 메시지에 저장된 파일과 연결합니다. OpenAI 답변에 파일 인용이 없는 링크는
  해당 턴의 컨테이너에서 경로가 정확히 일치하는 생성 파일을 찾습니다. 이미지는
  본문에 표시하고 다음 메시지의 첨부로 다시 쓸 수 있습니다.
- 파일 저장은 모델이 끝난 뒤 `FINALIZE_TIMEOUT` 안에서 하며, 그동안 스트림 리스를
  유지합니다. 저장하지 못한 파일은 카드에 표시합니다.

## 커넥터와 클라이언트 도구

원격 MCP 도구는 모든 프로바이더에 `mcp_search_tools`, `mcp_call_tool` 두 함수로
보입니다([README](README.md#커넥터mcp)). "확인" 모드의 호출은 소유자의 허락을 최대
10분 기다립니다. 턴 하나에서 도구 왕복은 최대 25번입니다. 게스트는 커넥터를 쓸 수
없습니다.

## 스트리밍 프로토콜

턴 요청(`send`, `regenerate`, `edit`)은 SSE 이벤트로 답합니다.

- `message`: 대화, user·assistant 메시지 메타데이터
- `delta`: 답에 붙는 텍스트
- `part_start`, `part_delta`, `part_end`: 구조화된 파트(생각, 도구 호출, 코드,
  코드 결과, 출처)
- `file`: 생성 파일이 저장됨
- `notice`: `attachments_omitted`, `tools_effective`, `pause_limit`,
  `files_failed`
- `usage`, 그리고 `done` 또는 `error`

`done`은 최종 상태가 DB에 저장된 뒤에만 보냅니다. 오류에는 `kind`
(`context_too_long`, `auth`, `rate_limit`, `overloaded`, `timeout`,
`output_too_large`, `output_limit`, `thinking_only`, `empty` 등)가 붙어 화면이
안내 문구를 고르고, 같은 값이 메시지에도 저장됩니다.

## 메모리 상한

큰 데이터는 예산 없이 들고 있지 않습니다. 턴 하나에 쌓이는 파트는
`TURN_MAX_BYTES`로, 프로세스 전체의 큰 버퍼(인라인 첨부, 도구 결과, 프로바이더
프레임)는 `BIG_BUFFER_BYTES`로 제한합니다. 업스트림 SSE 이벤트 크기에도 한도가
있습니다. 예산을 넘을 요청은 메모리를 늘리지 않고 깔끔하게 실패합니다.
