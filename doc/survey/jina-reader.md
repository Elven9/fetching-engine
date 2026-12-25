# Jina Reader

Open-source branch of the service behind `r.jina.ai` (URL → LLM-ready markdown) and `s.jina.ai`
(search → markdown of the top results). Surveyed 2026-12-07 at upstream commit
[`a9c8d46`](https://github.com/jina-ai/reader/tree/a9c8d46c1e4f8a2f4a4fe19e0f154c115d2aa974)
(no release tag; package `0.5.0`, Apache-2.0). Deployment:
[jina-reader-deploy.md](jina-reader-deploy.md).

## What it is

A TypeScript/Node (≥22.15) server (Koa + civkit, multi-threaded) that turns web pages, PDFs, MS
Office documents and images into markdown, HTML, text or screenshots.

| Endpoint | Code | Does |
|---|---|---|
| `GET /<url>`, `POST / {url}` | `src/api/crawler.ts` | 1 URL (or uploaded HTML/file) → content |
| `GET /<query>`, `/search` | `src/api/searcher.ts` | Search, then read the top 5 results through the crawler |
| SERP host | `src/api/serp.ts` | Raw search results, no page reading |

No site crawl / map: one page per request (the README points to a Colab notebook for whole sites).

### Inputs

- **Web pages**: fetched by an engine (below).
- **PDF**: PDF.js. **Word/Excel/PowerPoint**: LibreOffice → PDF/HTML, then the same path.
- **Images**: captioned by a VLM (`gemini-2.5-flash-lite` by default, not OCR).
- **Uploads**: `html` (string), `file` / `pdf` (base64 or multipart) in the POST body.

### Page fetching: engines (`x-engine`)

| Engine | What |
|---|---|
| `browser` | Headless Chrome via Puppeteer (`src/services/puppeteer.ts`) |
| `curl` | `curl-impersonate` (Chrome TLS fingerprint), no JS, simulated cookie layer |
| `cf-browser-rendering` | Cloudflare Browser Rendering REST API (needs `CLOUD_FLARE_API_KEY`; rate-limited, fallback/testing) |
| `auto` (default) | Tries curl first, uses the browser when the request or page needs it |

### HTML → markdown

`@mozilla/readability` cleans the page, then a turndown-style rule engine converts it. Optional
ReaderLM v2 (small model) path. `X-Respond-With: markdown` skips readability (whole page).

### Main request options (`x-*` headers or JSON body; source of truth `src/dto/crawler-options.ts`)

- Output: `x-respond-with` = `markdown` / `html` / `text` / `screenshot` / `pageshot` /
  `frontmatter` / `markdown+frontmatter`; `Accept: application/json` for JSON.
- Scope: `x-target-selector`, `x-remove-selector`, `x-wait-for-selector`.
- Timing: `x-timeout` (≤180 s), `x-respond-timing` (`html` … `network-idle`).
- Size: `x-max-tokens` (truncate), `x-token-budget` (reject).
- Links/images/media: `x-retain-links`, `x-retain-images`, `x-retain-media`,
  `x-with-links-summary`, `x-with-images-summary`, `x-with-generated-alt`.
- `x-markdown-chunking` (`h1`–`h5` heading split, `s1`–`s5` structured split).
- `x-preset` = `reader` / `index` / `research` / `agent` / `spider` (only fills unset options).
- Fetch control: `x-set-cookie`, `x-proxy-url`, `x-user-agent`, `x-locale`, `x-referer`,
  `x-no-cache` / `x-cache-tolerance`; body-only `customHeader`, `injectPageScript`,
  `injectFrameScript`.

## Customization (options in use)

Per-request options picked for our use, besides the output/scope/size options above. Headers on
`GET`; on `POST` the same options go in the JSON body (camelCase), e.g. `{"viewport": {...}}`.
Source of truth: `src/dto/crawler-options.ts` (`CrawlerOptions`) and
`src/dto/turndown-tweakable-options.ts`.

### Browser

| Option | Header / body | Notes |
|---|---|---|
| Viewport | body `viewport` | `{width, height, deviceScaleFactor, isMobile, isLandscape, hasTouch}`, default 1280×1280; no header |
| User agent | `x-user-agent` / `userAgent` | Overrides the browser/curl UA |
| Locale | `x-locale` / `locale` | Browser locale; also sent as `Accept-Language` |
| Referer | `x-referer` / `referer` | |
| Do Not Track | body `doNotTrack` | Also marks the result private (not cached) |

### Page cleanup

| Option | Header / body | Notes |
|---|---|---|
| Remove elements | `x-remove-selector` / `removeSelector` | CSS selectors (comma + space separated in the header) |
| Remove overlays | `x-remove-overlay` / `removeOverlay` | Modals, cookie banners |
| Detach hidden elements | `x-detach-invisibles` / `detachInvisibles` | Drops computed `display:none` before the snapshot; implies browser, disables cache |
| Inline iframes | `x-with-iframe` / `withIframe` | `true` or `quoted` |
| Inline shadow DOM | `x-with-shadow-dom` / `withShadowDom` | |
| Keep data-URL images | `x-keep-img-data-url` / `keepImgDataUrl` | Otherwise converted to object URLs (markdown only) |
| Disable GFM | `x-no-gfm` / `noGfm` | No GFM tables etc. |

### Markdown style (Turndown pass-through)

Headers `x-md-<option>` (kebab-case), or body `markdown: { ... }` (camelCase).

| Header | Values |
|---|---|
| `x-md-heading-style` | `atx` (`#`), `setext` (underlined) |
| `x-md-hr` | Any string, 1–128 chars |
| `x-md-bullet-list-marker` | `-`, `+`, `*` |
| `x-md-em-delimiter` | `_`, `*` |
| `x-md-strong-delimiter` | `**`, `__` |
| `x-md-link-style` | `inlined`, `referenced`, `discarded` |
| `x-md-link-reference-style` | `full`, `collapsed`, `shortcut`, `discarded` |

### Rules

| Option | Header / body | Notes |
|---|---|---|
| robots.txt | `x-robots-txt` / `robotsTxt` | Obey the target's robots.txt; value = bot UA to check as |
| Assert status | `x-assert-status-code` / `assertStatusCode` | Rejects with 422 if the page status differs (see Target HTTP status code) |

### Base URL for links

`x-base` / `base`: `initial` (default; resolve relative links against the requested URL) or `final`
(against the URL after redirects; with uploaded `html` that is the `blob:<sha256>` placeholder, so keep
`initial` there). Presets set `final`.

### Example

```sh
curl -X POST localhost:3000/ -H 'Content-Type: application/json' -H 'Accept: application/json' -d '{
  "url": "https://myservice/page",
  "respondWith": "markdown",
  "viewport": {"width": 1440, "height": 900},
  "locale": "zh-TW",
  "removeSelector": ["nav", "footer", ".ads"],
  "removeOverlay": true,
  "markdown": {"headingStyle": "atx", "bulletListMarker": "-", "linkStyle": "referenced"},
  "assertStatusCode": 200,
  "base": "initial"
}'
```

## Target HTTP status code

Surveyed 2026-12-10 (code unchanged at `a9c8d46`; live on vbm, see
[jina-reader-deploy.md](jina-reader-deploy.md)).

**Reader's own HTTP status does not mirror the target's.** A fetched page answers **200** whatever the
target returned (404, 403, 500, ...). The target status is only reported as **text**:

- `snapshot.status` / `statusText` come from curl (`sideLoaded.status`, `src/api/crawler.ts`) or
  Puppeteer's navigation response (`src/services/puppeteer.ts`).
- If it isn't 2xx/3xx (`code < 200 || code >= 400`), the formatter adds
  `warning: "Target URL returned error <code>: <text>"` (`src/services/snapshot-formatter.ts:801-810`,
  also `:1006`). 2xx/3xx → no warning, so a 200 is not stated explicitly.
- `_finalFormat` (`src/api/crawler.ts:542`) sets no code (default 200); its only extra header is
  `X-Usage-Tokens`. No `X-Status`-like header, no numeric status field.

Where the warning shows up:

| Output | Field |
|---|---|
| text (default) | `Warning: Target URL returned error 404: Not Found` line before `Markdown Content:` |
| JSON (`Accept: application/json`) | `data.warning` (key absent on success); envelope `code: 200, status: 20000` |
| `x-respond-with: frontmatter` | `warning: "..."` frontmatter key |

Only way to get a real non-200: **`x-assert-status-code: <n>`** / `assertStatusCode`. Mismatch →
**422** `AssertionFailureError` `"Expected status code 200 but got 404"` (JSON body even for text
requests). The compared status is the **final** one after redirects (redirect → 200; asserting 302
fails with "got 200").

Reader's own errors do use HTTP codes: unresolvable domain → **400** `ParamValidationError`;
no content → 422; JSON body `{code, status, name, message}`.

Live tests (vbm, 2026-12-10):

| Target | Reader HTTP | Indicator |
|---|---|---|
| `example.com` | 200 | no warning |
| `httpbin.org/status/404` / `403` / `500` | 200 | `Warning: ... 404/403/500` (both `auto` and `x-engine: browser`/`curl`) |
| GitHub 404 page | 200 | warning + the full 404 page body as markdown |
| same + `x-assert-status-code: 200` | **422** | "Expected status code 200 but got 404" |
| `httpbin.org/redirect-to?url=example.com` | 200 | no warning; `URL Source` is the **requested** URL, final URL not reported |
| `no-such-host.invalid` | **400** | "Domain ... could not be resolved" |

Side effects: an empty-body error (httpbin) is rendered by Chrome as its own error page ("HTTP ERROR 404"),
which becomes the content; with `x-engine: curl` the content is empty.

For our management layer: request JSON and treat `data.warning` matching
`/^Target URL returned error (\d{3})/m` as the target status (absent → 2xx/3xx), or send
`x-assert-status-code: 200` and treat 422 as "target not OK" (but then the code itself is only in
the message text, and the page body is lost). The warning text is not a stable API; pin the image.

## LLM features: not used in our deployment

Decision: our deployment uses Reader only for fetching, cleanup and markdown. All LLM/VLM features
stay off; if we need an LLM step, we run it ourselves on Reader's markdown output.

What exists and its state on self-host:

| Feature | Trigger | Self-host state |
|---|---|---|
| Captions for images on a page | `x-with-generated-alt: true` | Works only with a key: hard-coded `google/gemini-2.5-flash-lite` via OpenRouter (`OPENROUTER_API_KEY`), or Vertex when `GCLOUD_PROJECT` is set (`src/services/alt-text.ts`). No key: warning logged, images stay uncaptioned |
| Describe an image URL / uploaded image | image input | Broken: calls `jina-vlm`, whose client is commented out (`src/services/common-llm/jina-vlm.ts`, `src/services/binary-extractor.ts`) |
| ReaderLM-v2 (LLM HTML → markdown, `instruction` / `jsonSchema` extraction) | `x-respond-with: readerlm-v2` | Broken: client commented out (`src/services/common-llm/reader-lm.ts`) |
| `vlm` output (screenshot → Gemini → markdown) | `x-respond-with: vlm` | Broken: code path commented out (`src/api/crawler.ts` `iterSnapshots`); returns only plain text |

Model endpoints (OpenRouter, OpenAI, Anthropic) are hard-coded in `src/3rd-party/*.ts`; no env
var points them at another server (e.g. CLIProxyAPI). Captioning is also gated to internal
requests (see the internal-request caveat under Self-host).

How to keep them off:

- Don't set `OPENROUTER_API_KEY`, `GCLOUD_PROJECT`, `GOOGLE_AI_STUDIO_API_KEY`, `OPENAI_API_KEY`,
  `ANTHROPIC_API_KEY`, `REPLICATE_API_KEY` (or `SECRETS_COMBINED` containing them).
- Callers shouldn't send `x-with-generated-alt`, `x-respond-with: readerlm-v2 | vlm`, `instruction`
  or `jsonSchema`. Without keys, the first is skipped silently; the others fail.
- Don't send image URLs/uploads expecting a description.

## Self-host

```sh
docker run --rm -p 3000:8081 ghcr.io/jina-ai/reader:oss   # 8080 = h2c, 8081 = HTTP/1.1
curl http://localhost:3000/https://example.com
```

The image bundles Chrome, LibreOffice and CJK fonts. Licensed assets (MaxMind GeoLite DBs, Source Han
Sans, user-agent list) come from `npm run assets:download` when building from source.

| Stage | Storage | Self-host |
|---|---|---|
| 0 (default) | None: stateless, no cache, no rate limit | ✅ |
| 1 | S3-compatible bucket cache (`GCP_STORAGE_ENDPOINT/BUCKET/ACCESS_KEY/SECRET_KEY`; MinIO via `docker compose`) | ✅ |
| 2 | MongoDB index + rate limiting + billing (SaaS) | ❌ stripped |

Needs keys (see `CONTRIBUTING.md` env table):

- Search: `SERPER_SEARCH_API_KEY`, `JINA_SERP_API_KEY`, Thordata/BrightData SERP keys (there are
  also Puppeteer Google/Bing scrapers in `src/services/serp/`).
- VLM captions: `GOOGLE_AI_STUDIO_API_KEY` / OpenAI / Anthropic / OpenRouter.
- Proxy pool (`x-proxy`): Thordata / BrightData URLs. `x-proxy-url` (your own proxy) needs nothing.

URL → markdown itself works without any key.

### Caveat: "internal" requests unlock gated features

The oss branch has no user accounts (`src/dto/base-auth.ts`). A request is **internal** when its
`ctx.ip` is in a private/non-public range. Non-internal callers:

- fail on gated options (`saasAssertTierPolicy` in `src/api/crawler.ts`): generated alt text,
  `injectPageScript`/`injectFrameScript`, `x-with-iframe`, `cf-browser-rendering`,
  `engine=browser` with HTML output, ReaderLM. `assertUser()` throws "Not implemented" because
  there are no accounts;
- are anonymous: `proxy` forced to `none`, HTML output forced to the curl engine;
- fail with a Bearer token ("Not implemented").

No trusted-proxy setting was found, so behind a reverse proxy (Caddy, cloudflared) callers likely
appear as the proxy's private IP, i.e. **everyone becomes internal**. Don't expose Reader without
auth in front of it (or a replaced `AUTH_DTO_CLS` in `src/config.ts`).

## Blob storage (bucket): not connected

Decision: our deployment runs **without a bucket** (stateless). Caching lives in our own fetching
system, where we control keys (auth-aware, case-sensitive) and TTLs. Every Reader request fetches live.

How it works, in case we revisit:

- Enabled by `GCP_STORAGE_ENDPOINT` + `GCP_STORAGE_BUCKET` (or `GCLOUD_PROJECT`), credentials
  `GCP_STORAGE_ACCESS_KEY` / `SECRET_KEY` / `REGION` (`src/config.ts`,
  `src/services/default-bucket.ts`, MinIO client → any S3-compatible store). Without it, the no-op
  `StorageLayer` (`src/db/noop-storage.ts`) ignores writes and finds nothing.
- `CACHE_LOCAL_STORAGE_ROOT` (listed in `CONTRIBUTING.md`) is **not used anywhere in `src/`**: no
  local-disk cache.

| Bucket path | Contents | Use |
|---|---|---|
| `page-cache/<md5(url)>` | Index record (createdAt, expireAt, screenshot flags) | Cache lookup |
| `snapshots/<id>` | Raw snapshot (HTML, text, metadata), not formatted output | Cache hit → re-format, no fetch |
| `screenshots/<id>[/<page>]`, `pageshots/<id>` | PNGs | Cached screenshots |
| `instant-screenshots/<uuid>` | PNG of a `screenshot`/`pageshot` response | 302 to a signed URL |
| `image-alts/<digest>` | Generated captions | LLM feature (off) |
| `domain-blockade/`, `asn-blockade/` | Abuse blocks (1 h) | Anonymous non-internal callers only |
| `consecutive-error/<md5(url)>` | Failure counter | File URLs rejected after > 10 failures |
| `serp-results/` | Search results | Search service only |

Cache behaviour (`src/api/crawler.ts`: `getUrlDigest`, `queryCache`, `setToCache`, `index-snapshot`
handler; `isCacheQueryApplicable` in `src/dto/crawler-options.ts`):

- Key: md5 of the **lowercased** URL, fragment dropped unless `#/` → case-only URL differences collide.
- Fresh if younger than `x-cache-tolerance` (default 1 h, `cacheValidMs`); `x-no-cache` / tolerance 0
  skip it; locale must match.
- `expireAt` = 7 days (`cacheRetentionMs`) is only metadata: nothing deletes objects; a bucket would
  need a lifecycle rule.
- Read skipped with `setCookies`, injected scripts, `viewport`, `instruction`, `removeOverlay`,
  `detachInvisibles`. Write skipped with cookies, `doNotTrack` / `detachInvisibles`, injected
  scripts, `viewport`, intermediate or not-mutation-idle browser snapshots, thin (< 200 tokens)
  non-200 / captcha pages. `html` uploads never use the cache.
- **`customHeader` does not prevent caching**: a page fetched with `Authorization` would be cached
  under its URL and served to the next caller without auth for up to 1 h. Another reason not to
  connect a bucket while we send auth headers (else always send `x-no-cache: true` with them).
- Screenshots: without a bucket `screenshot` / `pageshot` return the PNG inline (200 `image/png`);
  with one, a 302 to a signed bucket URL (valid 4 h) that callers must be able to reach.

## Resource management (one instance)

Short version: **one Chrome process per instance, one fresh tab (in its own incognito-like browser
context) per browser-rendered request, closed after use; no cap on concurrent tabs.** Jina relies on
Cloud Run (fixed per-instance concurrency + autoscaling) for load control, not on an in-process queue.

### Request lifecycle (`auto` engine)

1. **curl first**: curl-impersonate fetches the URL in-process (`src/api/crawler.ts`, after the
   `CF_BROWSER_RENDERING` branch).
2. **Non-HTML** (PDF, Office, JSON, text, ...): handled from the curl result; **no tab**.
3. **HTML, browser not needed** (`browserIsNotRequired()` and respond timing `html` /
   `visible-content`): curl result returned; **no tab**. Default timing is `resource-idle`, so plain
   requests usually go on to step 4.
4. **Browser**: take a pre-opened tab from the spare pool. Request interception serves the main
   document from **curl's response** (`sideLoad.impersonate`), so it isn't downloaded twice; media
   requests are aborted. Wait for the respond timing, snapshot.
5. curl's snapshot is kept as a **backup** if the browser step fails.
6. **Ditch**: tab + its browser context closed in a `finally` (`ditchPage`); tabs are never reused.
7. **Convert**: jsdom parse, Readability, markdown run in **worker threads**.

### Resources

| Resource | Count | Limit / notes |
|---|---|---|
| Chrome | 1 per instance (`PuppeteerControl` singleton, `puppeteer.launch` once); SERP has its own in `src/services/serp/puppeteer.ts` | Relaunched on crash |
| Tabs | 1 per browser-rendered request, each in `browser.createBrowserContext()`; 1–2 pre-warmed spares (`__loadedPage`, refilled when ≤1) | **No cap**; force-closed after 5 min |
| Sub-requests per tab | `PageReqCtrlKit`: 100 in flight, rest queued | Page halted at >3300 requests, >1000 document requests or >200 domains ("abuse") |
| curl | In-process libcurl, 1+ per request | 30 s default timeout, no cap |
| Worker threads | civkit `@Threaded()` (jsdom, formatter, PDF, canvas, robots, geoip); `maxWorkers` = physical cores (halved if hyper-threaded), 2 started at boot | `src/services/threaded.ts` |
| LibreOffice | New `soffice` process per Office conversion | **No cap / queue** (`src/services/soffice.ts`) |
| Big pages | Markdown degraded to plain text when `maxElemDepth` > 256, `elemCount` > 80k (or > 10k for anonymous, non-internal callers) | `src/services/snapshot-formatter.ts` |
| Text/HTML bodies | Rejected over 32 MB | `src/services/binary-extractor.ts` |

Chrome also runs its own renderer/GPU/network subprocesses, so `ps` shows many Chrome processes;
Reader launches only one browser.

### Failure handling

- Browser `disconnected` → `crippled`: spares and live pages dropped, relaunch on next
  `serviceReady()`; > 5 crashes emits a fatal error (`process.exit` commented out).
- `newPage()` failure → `SIGKILL` Chrome, caller gets `ServiceNodeResourceDrainError` (retry).
- `BlackHoleDetector` (stalled-instance watchdog) only runs with `NODE_ENV=prod*`.

### For our deployment

- Put a **concurrency limit per instance** in our management layer: browser requests ≈ tabs
  (each a full browser context, roughly 50–300 MB), Office uploads ≈ `soffice` processes.
- Requests that stay on curl (non-HTML, or `x-respond-timing: html` / `visible-content` without
  browser-only options) are much cheaper.
- Scale out with more stateless containers behind a load balancer.

## JSON / CSV and other text responses: handled outside Reader

Decision: our management layer filters out JSON (and CSV) targets and fetches them with our own
curl-impersonate (or equivalent) tool. Reader only gets web pages and documents.

How Reader treats them (`src/services/binary-extractor.ts:84-90`):

- `application/json` and any `text/*` except `text/html` / `text/xml` (so `text/csv`,
  `text/plain`, `text/tab-separated-values`) are read as text (≤ 32 MB) and wrapped as
  `<pre>${text}</pre>` in a minimal HTML page. **Not HTML-escaped**: `<` / `&` in the data are
  parsed as HTML.
- `auto` engine: non-HTML curl responses are returned without opening a tab (cheap).
- Output by mode:
  - `x-respond-with: text` → `snapshot.text`, i.e. the original body unchanged.
  - markdown / default `content` → the `<pre>` goes through the markdown converter (code block,
    default style `indented`); escaping issue above can alter the data. `content` falls back to the
    raw text only if the conversion looks poor (`isPoorlyTransformed`).
  - Wrapped in the usual `Title:` / `URL Source:` envelope (or JSON `data.content`).
- No structure: no CSV → markdown table, no JSON parsing.
- **CSV has no special handling at all** (no `csv` anywhere in `src/`). Uploading a `.csv` file: the
  extension isn't in `argumentContentType`, so without an explicit `text/csv` type it becomes
  `application/octet-stream` and fails with "unexpected content type". A server sending CSV as
  `application/octet-stream` fails the same way.
- Excel (`.xls`/`.xlsx`) is different: LibreOffice → HTML/PDF, so tables likely come out as
  markdown tables (not verified).
- Reader always GETs the target: curl supports `method` / `body` internally (`src/services/curl.ts`)
  but no request option sets them, so POST APIs aren't reachable.

## Links and documents on a page

Decision: Reader never follows links; our management layer does the fan-out.

- One request = one document. Links to PDFs / Word files etc. become plain markdown links
  (`[Annual report](https://site/report.pdf)`), shaped by `x-retain-links` and `x-md-link-style`.
- `x-with-links-summary: true | all` + `Accept: application/json` returns a `links` object (unique or
  all links; `src/services/snapshot-formatter.ts:826-839`) to pick document URLs from.
- **Exception: the URL itself is a document.** If the main navigation response (e.g. a download link
  that redirects) is a PDF or Office type (`acceptedBlobMimetypes`, `src/services/puppeteer.ts`),
  it's recorded as a blob, re-fetched with curl and parsed (`src/api/crawler.ts:877-889`). Only the
  main response counts.
- **Embedded viewers** (`<iframe src="x.pdf">`, `<embed>`, `<object>`): not extracted. Iframes are
  ignored by default; `x-with-iframe` inlines iframe DOM text, which a Chrome PDF viewer likely
  doesn't have (not verified).

Our flow: fetch the page with `x-with-links-summary` → filter document URLs (extension or `HEAD`
content type) → send each as its own Reader request (usually the curl path, no tab) → merge results.

## Supported content types

Summary: besides HTML, **6 kinds of files** (PDF, Word, Excel, PowerPoint, XML feeds/sitemaps, images),
plus text/JSON wrapped as text. Images give no content on self-host.

Dispatch: `src/services/binary-extractor.ts` (`createSnapshotFromBlob`, `localFileToSnapshot`);
upload extension → type in `argumentContentType`.

| Type | Content types | Upload ext | Handling |
|---|---|---|---|
| HTML | `text/html`, `application/xhtml+xml`, missing type | `html`, `htm` | Normal page pipeline (≤ 32 MB) |
| Plain text / JSON | other `text/*`, `application/json` | `txt`, `json` | Wrapped in `<pre>` (see JSON / CSV section) |
| XML | `text/xml`, `application/xml`, `*+xml` | — | RSS, Atom, sitemap index, sitemap `urlset` parsed into items/links (`xmlTextToSnapshot`, `src/services/jsdom.ts`); other XML not checked |
| PDF | `application/pdf` | `pdf` | PDF.js text + rendered pages |
| Word | `application/msword`, `vnd.ms-word`, `…wordprocessingml.document` | `doc`, `docx` | LibreOffice → HTML/PDF |
| Excel | `vnd.ms-excel`, `ms-excel`, `…spreadsheetml.sheet` | `xls`, `xlsx` | LibreOffice (`SinglePageSheets` PDF) |
| PowerPoint | `ms-powerpoint`, `vnd.ms-powerpoint`, `…presentationml.presentation` | `ppt`, `pptx` | LibreOffice |
| Image | `image/*` | `jpg`, `jpeg`, `png`, `gif`, `bmp`, `svg`, `webp` | Caption via `jina-vlm` → **no content on self-host** (client stubbed) |

- Anything else (`application/octet-stream`, zip, ODF `.odt`/`.ods`, `.rtf`, `.epub`, CSV sent as
  binary, ...) fails: "unexpected content type".
- ODF would be easy to add: LibreOffice converts it, but Reader's Office list
  (`SOfficeControl.supports`, `src/services/soffice.ts:38-47`) and the extractor's type checks only
  have Microsoft types. Adding the ODF types there is likely enough (not tried).
- Useful for crawling: send a `sitemap.xml` (or RSS/Atom feed) with `x-with-links-summary` to get its
  URL list for fan-out.
- `x-page` / `page` picks a page of an uploaded PDF/Office file; `pagesToRender` is that page + the next 1–2
  (Excel: 1); whether text extraction is limited to those pages too was not verified. Test with a
  long PDF before relying on Reader for multi-page documents.

## Custom fetching / authenticated sites

There is **no engine plugin system**: `ENGINE_TYPE` is a fixed enum (`src/dto/crawler-options.ts:22`)
dispatched with `if` branches in `src/api/crawler.ts`. Options, simplest first:

1. **Per-request auth, no code change.** Cookies (`x-set-cookie` / `setCookies`), headers (`customHeader`
   in a JSON POST body, no `x-` header for it; applied to both curl and browser engines), scripts run
   before page load (`injectPageScript`, e.g. set a `localStorage` token), or `x-proxy-url` to a proxy
   that adds auth. Requests with cookies are not cached.
2. **Fetch yourself, POST the HTML (preferred for complex logins).** See below.
3. **Use your own Chrome.** Browser is started with `puppeteer.launch({ executablePath:
   process.env.OVERRIDE_CHROME_EXECUTABLE_PATH })` (`src/services/puppeteer.ts:744`). A wrapper script
   that adds `--user-data-dir=<logged-in profile>` gives a pre-authenticated browser without code
   changes (untested). Or fork: `puppeteer.connect({ browserWSEndpoint })`; on disconnect it calls
   `browser.close()` / kills the process, which would shut down a shared Chrome (use `disconnect()`).
   SERP has its own launch in `src/services/serp/puppeteer.ts`.
4. **New engine (fork, ~30–50 lines).** Copy the `CF_BROWSER_RENDERING` pattern
   (`src/api/crawler.ts:1096-1107`, also `:1748`): add an enum value, a service with
   `fetchContent(url): Promise<string>`, and a branch that builds a `PageSnapshot` from the HTML.

Don't expose an instance that carries credentials: anyone reaching it can read the private service.

## HTML cleaning only (bring your own HTML)

Reader works as a pure HTML → markdown service:

```sh
curl -X POST localhost:3000/ \
  -H 'Content-Type: application/json' -H 'Accept: application/json' \
  -H 'X-Respond-With: markdown' \
  -d '{"url":"https://myservice/page","html":"<html>...rendered DOM...</html>"}'
```

- `html` takes priority over fetching even when `url` is also given (`cachedScrap`,
  `src/api/crawler.ts:906-912`); nothing is fetched.
- Same pipeline as fetched pages: readability + markdown rules, selectors, retain/summary options,
  chunking, token limits.
- Pass the original `url`: relative links resolve against it (`base: initial`, default; tested in
  `tests/e2e/base-url-resolution.test.ts`). Without it the base is a `blob:<sha256>` placeholder.
- No JS runs on the given HTML: send the rendered DOM (e.g. Puppeteer `page.content()`). Browser-only
  options (`x-wait-for-selector`, `x-timeout`, `screenshot`/`pageshot`) don't apply.
- Readability can drop content on non-article pages (dashboards, tables); use
  `X-Respond-With: markdown` or `x-target-selector` there.
