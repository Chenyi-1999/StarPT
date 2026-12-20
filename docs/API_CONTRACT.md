# PTMove v0.2 legacy API contract

This section documents the legacy Python service only. The native Go STARPT automation API has different rule fields and is documented below; do not use the legacy `official_policy` behavior to configure native STARPT.

v0.2.0 adds JSON site profiles, frozen routes/rules, schema2 worker claims and the scoped AI API; see SITE_PROFILES.md and AI_API.md. v0.1.1 added encrypted secret `qb_api_key`. It takes precedence over qB username/password and uses the official qB 5.2+/WebAPI 2.14.1+ Bearer API mode, never auth/login/logout. NAS workers must now use execution_schema=2; legacy claims return409.

PTMove API service. Python 3.12/FastAPI + SQLite, static HTML/CSS/JS frontend, pull-based NAS worker. Controller deployment uses152 public port18120; use HTTPS or a trusted encrypted channel for external API credentials. All source/target HTTP operations happen on NAS. No real publishing without configured credentials and explicit rule enablement.

## Invariants

- Default source `https://zmpt.cc`, target `https://pt.novahd.top`; configurable registered NexusPHP profiles, snapshots preserve existing task destinations; no tracker mutation of an existing torrent. Restricted/limited/episode/unknown-permission items fail closed.
- Rules disabled initially. Preview and demo never download/publish. A monthly run is unique per Shanghai calendar month. Worker leases are durable and fenced by lease token. At most one active transfer per worker; expired transfers that may have published require reconciliation, never blind repost.
- Reserve a monthly slot and full candidate download size atomically before transfer; maximum 6 slots/60 GiB by default. A published or uncertain task keeps its slot. Failed download keeps full reserved bytes conservatively (partial bytes are never refunded blindly); pre-download cancel may release. Preview no quota impact.
- Authentication: password login, signed HttpOnly session cookie, mutation CSRF header `X-CSRF-Token`; worker bearer separate from admin. Cookie/password/passkey secret fields encrypted at rest and redacted from UI/logs. Site URLs cannot be changed to protected 81 server.

## Stable JSON

Rule keys: `source_site` zmpt, `target_site` novahd, `enabled` false, `day` 1, `hour` 2, `minute` 0, `monthly_limit` 6, `min_size_gib` 1, `max_size_gib` 10, `monthly_budget_gib` 60, `min_seeders` 3, `min_leechers` 0, `candidate_limit` 50, `official_policy` `prefer` (only/prefer/exclude), `categories` ["movie"], `publish_interval_seconds` 600, `max_download_hours` 24, `max_run_hours` 72, `source_max_age_days` 30. Numbers validated server-side. Schedule timezone Asia/Shanghai.

Candidate object: `id`, `source_id`, `title`, `size_bytes`, `seeders`, `leechers`, `official` boolean, `category` movie/tv/other, `detail_url`, `download_url`, `restricted` boolean, `restriction_reason`, `permission_verified` boolean, `target_exists` boolean|null, `target_work_exists` boolean|null, `info_hash` optional, `release_group`, `published_at`, `selected` bool, `reason`, `rank`, `metadata` object. Unknown duplicate result/permission cannot be selected. IDs controller assigned for stored rows.

Task: `id`, `candidate_id`, `candidate` object, `run_id`, `month`, `status` queued/leased/downloading/preparing/publishing/published/seeding/succeeded/failed/needs_review/cancelled, `message`, `published_url`, `created_at`, `updated_at`, `worker_id`, `lease_token` (worker only), `lease_expires_at`, `source_hash`, `target_hash`, `downloaded_bytes`, `publish_attempted` boolean. New transfer success requires target verification, not upload response alone. `publishing` checkpoint set immediately BEFORE external POST. Abandoned publishing becomes needs_review.

Settings keys: `source_cookie`, `target_cookie`, `source_rss_url`, `qb_url`, `qb_username`, `qb_password`, `qb_save_path`, `media_root`, `ptnexus_url`, `ptnexus_username` (default admin), `ptnexus_downloader_id`, `ptnexus_password`. Empty defaults otherwise. UI GET never returns secrets, including RSS URLs, and returns `configured_secrets` map. PUT omitted secrets preserve existing values; empty secret explicitly clears. Service base URLs cannot contain userinfo/query; Legacy source_rss_url host remains zmpt.cc; per-site credentials use the selected site origin. Worker receives full settings through worker endpoint only.

## Admin endpoints

- POST `/api/auth/login` {password} -> {authenticated:true,csrf_token}; GET `/api/auth/session` -> {authenticated,csrf_token}; POST `/api/auth/logout`.
- GET `/health` -> {status:"ok",version:"0.1.0"} no secrets.
- GET `/api/dashboard` -> {version,month,rule,quota:{used,limit,reserved_bytes,budget_bytes,succeeded,published},counts:{candidates,tasks,pending,succeeded,needs_review},workers:[],next_run_at,runs:[]}.
- GET/PUT `/api/rules` -> rule object.
- GET/PUT `/api/settings` -> settings redacted object + configured_secrets map.
- GET `/api/candidates` -> {items:[],total}; POST `/api/preview` {demo:false} -> enqueue scan job, or {demo:true} -> {items:[],demo:true} synthetic policy-only preview with no persistence or quota impact.
- POST `/api/runs` {mode:"manual"} -> creates scan job and run (enabled not required for manual, but still no publish until selected transfers submitted); worker scan is preview by default. Scheduled scans may enqueue eligible transfers only when rule.enabled true.
- GET `/api/tasks` -> {items:[],total}; POST `/api/tasks` {candidate_ids:[]} -> {items:[],queued,skipped:[]}, atomic monthly reservations. POST `/api/tasks/{id}/cancel` refunds only never-claimed jobs; POST `/api/tasks/{id}/retry` only safe stages, published task retry = seed_repair. POST `/api/tasks/{id}/reconcile` {published_url} accepts only a strict target details.php?id=numeric URL for an ambiguous publication and queues seed_repair without changing quota or permitting repost.
- GET `/api/events` -> {items:[]} newest first, severity/info + message + created_at.
- GET `/api/worker-compose` -> {compose:string} with worker token omitted, placeholders; admin downloads with own setup secret separately using POST `/api/worker-token` -> {token}. CSRF on token retrieval.

## Worker endpoints (bearer auth)

- POST `/api/worker/heartbeat` {worker_id,version,capabilities:{}}.
- GET `/api/worker/config` -> {rule,settings,version} (includes secrets, no logging).
- POST `/api/worker/claim` {worker_id,execution_schema:2} -> {job:null|{id,kind:"scan"|"transfer"|"seed_repair",lease_token,payload:{...},lease_expires_at}}. Transfer payload {task,candidate,rule,route,settings}; scan payload {run_id,scheduled,rule,route,settings}. Settings are decrypted for the claimed route only; route and rule are frozen.
- POST `/api/worker/jobs/{id}/renew` {worker_id,lease_token} -> {ok:true}.
- POST `/api/worker/jobs/{id}/checkpoint` {worker_id,lease_token,status,message,published_url?,source_hash?,target_hash?,downloaded_bytes?,publish_attempted?} -> {ok:true}. Refuse stale token; forbid clearing published_url/publish_attempted. Immediately checkpoint publishing before external upload.
- POST `/api/worker/jobs/{id}/complete` {worker_id,lease_token,success,result:{items?:[],status?,message?,published_url?,source_hash?,target_hash?,downloaded_bytes?}} -> {ok:true}. Scan results filtered/ranked and stored; scheduled run may enqueue within quota. Failed post-publish never returns to publish.

## v0.2 administrative and machine interfaces

- Admin PTGen settings use GET and PUT `/api/settings/ptgen`. GET and PUT return `{sources,legacy_cspt_configured}`. Each returned row includes `id,type,resolved_type,url,token_configured`.
- PUT accepts `{sources:[{id?,type,url,token?,clear_token?,use_legacy_cspt_token?}]}`. List order is query priority. Omit the ID for a new row or send an empty list to clear the configuration. Allowed types are `auto`, `cspt`, `universal`, `ourbits` and `generic`. Endpoints use public HTTPS. Providing a blank token retains the token for the same saved address and protocol. Set `clear_token` to clear it. Only an explicit `cspt` row may reuse the existing legacy token. Responses exclude token values.
- Admin site management: GET `/api/sites`, `/api/sites/schema`, `/api/sites/template`, `/api/sites/{id}/export`; POST `/api/sites/preview` profile object; POST `/api/sites/import` {profile,update}; PUT `/api/sites/{id}/credentials` {cookie?,rss_url?}.
- Admin API keys: GET/POST `/api/api-keys`; DELETE `/api/api-keys/{id}`. Creation {name,scopes:[read],expires_days:30} returns {token,key}; token is never returned again. GET `/api/ai-guide` returns copyable integration guide.
- AI Bearer endpoints and scope/idempotency rules are documented in AI_API.md. Authenticated `/api/v1/openapi.json` contains only machine routes. Global `/openapi.json` is disabled.

## Native downloader connection settings

The native administrator submits downloader settings with `POST /api/settings` and uses `POST /api/test_connection` to validate them. Downloader state, version, torrent lists and traffic use the URL in `host` for both modes. `use_proxy=true` also enables remote media processing and tests the selected host name on `proxy_port`. The read-only test validates the downloader API and, when enabled, makes a credentialed media route probe without opening a file or creating a job. `proxy_media_only` is still accepted and retained for configuration compatibility, while `use_proxy` determines the mode. Empty or omitted credential fields retain their saved values unless explicitly cleared.

## File ownership

Native Go/Vue 0.3.1 API management is documented in [API_MANAGEMENT.md](API_MANAGEMENT.md) and authenticated `/api/v1/openapi.json`. The Python interface descriptions above are retained for the legacy 0.2 service. Native `/api/v1/connection` checks a dedicated machine key without business effects; native administrator key management uses `/api/machine-keys`.

The native administrator plugin exposes `GET /api/plugins/tjupt/downloaders`, `POST /api/plugins/tjupt/preview` with `rss_url` and optional `max_gib`, `POST /api/plugins/tjupt/status` with `downloader_id` and `token`, and `POST /api/plugins/tjupt/retire` with those fields plus a single `hash`. Preview and status return `{items: [...]}` and do not mutate downloaders. Retire re-queries H&R and stops exactly one current, scoped qB task through the Feiniu channel. It returns `{ok: true}` on confirmation, HTTP 409 when the status cannot permit retirement, and HTTP 502 when the upstream result is unavailable. Request credentials are ephemeral and omitted from all response bodies.

Native automation settings are returned by `GET /api/plugins/tjupt/automation` and updated by `PUT /api/plugins/tjupt/automation`. The request directly contains `enabled`, `cleanup_mode` (`mark` or `delete`), `downloader_id`, `interval_minutes`, `min_gib`, `max_gib`, `total_limit_gib`, `buffer_hours`, `upload_threshold_kib`, `low_speed_minutes`, and `active_limit`. Preview also accepts optional decimal `min_gib` and `max_gib`. Changing settings under an active lease returns 409. Settings reads and writes do not themselves call the site or downloader.

The plugin page uses the administrator routes under `/api/plugins/tjupt/feed`. `GET` returns the saved settings, `rss_configured` and `hnr_configured` flags, the enabled and running state, and the last-run summary when available. `PUT` saves `downloader_id`, `interval_minutes`, `min_gib`, `max_gib`, `total_limit_gib`, `active_limit`, comma-delimited `tags`, `category`, optional `save_path` and optional boolean `add_to_top_of_queue`. Write-only `rss_url` and `hnr_token` update the stored credentials. Empty or omitted values preserve them. `clear_rss` and `clear_hnr_token` explicitly clear them. Reads and saves omit credentials and do not start a run.

`add_to_top_of_queue` defaults to false. Omission on save preserves the current value. When enabled, new formal and paused trial submissions pass `addToTopOfQueue=true` in the qB add request. Queue ordering takes effect when torrent queueing is enabled in qB. Saving does not change qB preferences or reorder torrents already present.

`tags` contains optional user tags. The feed adds the shared qB label `北洋园` and a temporary receipt marker. The receipt marker is removed only after ownership is recorded for the exact qB task. Qualified existing ledger entries are migrated incrementally. The H&R view reads both shared and legacy labels, while feed cleanup requires a matching ledger entry and verified exclusive ownership of the payload.

`POST /trial` makes a one-off attempt to add up to one qualifying qB task in a stopped state using the saved settings. It returns counts and a message. `POST /start` enables the regular RSS loop (one minute by default). `POST /stop` disables it. Both return the current settings view. `POST /preview` and `POST /status` read saved settings and reply with `{items: [...]}`. The first reads RSS candidates and the second queries the selected downloader and H&R records. The feed and the older `/automation` control are mutually exclusive.

The administrator-only `GET /api/plugins/tjupt/downloaders/:id/categories` returns `{items:[{name}]}` for the selected enabled qB downloader. The list is read-only. The feed's existing `category` setting stays blank for uncategorized downloads. A selected category is sent with newly added RSS and paused trial torrents. Existing tasks retain their downloader category and the persisted trial identity rules still apply.

Feed settings may include `cleanup_enabled` (defaults to false), `upload_threshold_kib` (defaults to 100) and `low_speed_minutes` (defaults to 60). Optional fields omitted by older callers retain their existing values. Enabling cleanup requires the saved H&R credential. Only the formal loop can retire tasks. For codes 20 and 21, it requires a complete, seeding task, two affirmative H&R checks at least 15 minutes apart, a continuous low-speed window and a final speed check.

The independent setting `cancel_cleanup_enabled` defaults to false, requires the H&R token and retains its value when omitted. Two checks at least 15 minutes apart must return the same cancellation code (40, 41 or 42) on the same H&R record, hash and torrent ID for this addition. A missing, ambiguous or changed result cannot authorize removal. This rule applies even to incomplete or paused downloads, regardless of upload speed. Both paths remove one owned qB task and its exclusive payload with `deleteFiles=true`. Activation, scope expansion and a change to the authorized downloader or path require explicit `cleanup_files_confirmed: true` in the settings PUT. A previously enabled rule stays selected after upgrade but cannot execute without confirmation. Disabling both rules revokes confirmation. The server checks the current downloader, ledger, addition time, plugin tags, trackers, original torrent, current file layout, shared references, mounted paths and lease. Missing or conflicting ownership evidence skips the whole task. An uncertain write requires reconciliation. The feed summary includes pending cancellation confirmations.

For the native feed, `active_limit: 0` removes the task-count cap while `total_limit_gib` and the individual size range continue to apply. A positive value sets an exact count cap. An omitted count retains the saved value. H&R status can return more than 50 tagged tasks, with at most 50 hashes per request to the site.

`POST /api/plugins/tjupt/feed/upload-limit` takes `{"enabled": true}` or `{"enabled": false}` and returns the updated feed view. This independent switch can be changed during the regular RSS loop. The view exposes `settings.use_site_upload_limit` (default false) and read-only `site_upload_limit_mbps` (a positive limit in the MB/s shown in site settings, 0 for unlimited, null when unavailable). The plugin uses the site's existing upload setting when adding new qB tasks, including paused trial adds. Regular settings saves retain this toggle. Existing qB tasks and qB global preferences are unaffected.

The automation response includes redacted `settings`, `rss_configured`, `write_configured`, `delete_configured`, `save_root`, `used_gib`, `last_run_at`, `last_message`, and `items`. Successful qB effects require a receipt for the exact action and hash. Unknown add/delete outcomes retain reservations and hold the execution lease while signed work may still be in flight. The first qualifying cleanup pass only sets the pending tag, even in delete mode.

Backend agent owns `ptmove/api.py`, `ptmove/db.py`, `ptmove/models.py`, `ptmove/policy.py`, `ptmove/security.py`, `ptmove/scheduler.py`, `tests/test_controller.py`, `tests/test_policy.py`. Export FastAPI `app` from api.py, Store from db.py. Policy exports `evaluate_candidates(items, rule)` -> list enriched/ranked dicts.

Frontend agent owns `ptmove/static/*` only. Root owns worker/adapters, packaging, docs, integration tests and CHANGELOG.md; root appends consolidated child records to avoid races.

## STARPT 任务记录中的 NovaHD 资料编辑

以下接口适用于原生 Go 服务的管理员 JWT。记录必须指向已成功发布的 NovaHD 详情，服务端在读取、生成草稿、预览、保存时均重新核对绑定账号归属及编辑权限。

| 方法和路径 | 输入 | 成功结果 |
| --- | --- | --- |
| GET `/api/publish_logs/:id/published_edit` | 发布日志 ID | `revision`、`screenshot_bbcode`、`mediainfo`、`details_url`、可核对时的 `cover_url` |
| POST `/api/publish_logs/:id/published_edit/media` | `screenshots`、`mediainfo` 布尔选择 | 飞牛返回 `screenshot_bbcode` 或 `mediainfo`。部分失败附 `field_errors` |
| POST `/api/publish_logs/:id/published_edit/preview` | `revision` 及变更字段 `screenshot_bbcode`、`mediainfo` | 简介、截图和 MediaInfo 的前后差异及 15 分钟有效的 `confirmation` |
| POST `/api/publish_logs/:id/published_edit/save` | 预览时的同一内容及 `confirmation` | 已回读核验时返回 `status: verified` |

截图只追加 Pixhost 图片并按图片去重。MediaInfo 文本经预览后可补充或更改。生成草稿会上传所选截图至 Pixhost，预览只读取站上资料。实际编辑前保存原文与预期改动，同一目标版本只提交一次。回读不一致或超时时返回 `status: unknown`，打开编辑重新读取站上资料即可核对。不会调用发布队列或改变 qB 做种状态。

更换封面时，预览仅传 `revision` 和 `cover_url`。服务端接受 Pixhost HTTPS 展示页、图片直链和对应缩略图地址，解析并核验可加载的原图。预览返回 `cover_url_before`、`cover_url_after` 和 `confirmation`。保存须传同一份 `revision`、`cover_url`，以及将 `cover_url_after` 原样传入的 `resolved_cover_url` 和 `confirmation`。封面操作需要单独提交，截图和 MediaInfo 字段禁止混传。保存后回读封面和站点表单，只有匹配预览时才返回已验证。

## 转种准备中的 MediaInfo

`POST /api/migrate/prepare_seed_info` 首先沿用草稿的完整媒体报告。报告缺失时，尝试从原简介或缓存简介的 `[quote]` 读取唯一的结构化 MediaInfo。识别成功后规范分行，补齐缺失的 `General` 标题，使用现有媒体校验规则，并在准备日志显示「MediaInfo 从简介提取」。无法确认引用时，使用已配置的飞牛媒体代理。禁转与分集限制继续由转种准备流程执行。

## Native STARPT automation hard filters

This section describes the native Go service and its authenticated `/api/v1` machine API. It supersedes the legacy policy descriptions above for native STARPT automation.

- Source candidates must be official releases. For ZmPT, query the official tag (`tag_id=3`) within the configured size bounds and request ascending torrent-size order (`sort=5&type=asc`). The adapter starts at the first page of that filtered result and advances within the scan limit. It prefers the seeder count from the matching ZmPT listing row and uses the detail page when that count is unavailable. Each result is verified against the exact size and seeder/leech thresholds. Across sources, eligible candidates found by the scan are scheduled in ascending order by verified size, with higher seeder counts first when sizes match.
- Auto cross-seeding requires an explicit source category for movies, TV series, TV shows, documentaries, animation, or short dramas. Music, music videos, audiobooks, other media and unknown categories are excluded before torrent metadata retrieval. For ZmPT, the worker reads the category only from the torrent detail's basic information section and ignores the other versions table. The worker checks the source category again before download and publication. Older saved previews without a category can still be viewed, and require a fresh preview before their candidate can be selected. A queued or downloaded task with a confirmed excluded category is stopped; its downloader task and files are retained.
- Never select restricted/no-cross-seed releases, episode-tagged releases, or items already downloaded by this account. A failed or unknown restriction, episode, or download-history check fails closed.
- Preview and pre-download use native target-site checks, including for ZmPT sources. A confirmed matching torrent is a duplicate. A failed request or unrecognized response stays pending verification.
- For new ZmPT runs, `batch_size` sets the maximum downloads per batch (default 20, range 1–100). The next batch waits until all downloads in the current batch finish. Before publication, STARPT verifies source restrictions and the reserved torrent. When NovaHD is the target, STARPT submits directly and uses the upload receipt to identify duplicates or count a confirmed new publication. Other target sites retain their native pre-publish checks.
- `duplicate_action` and `duplicate_directory` remain accepted for compatibility with existing settings, but do not trigger new duplicate cleanup in this workflow. STARPT automatically removes an owned source qB task and retains its files when every selected target has verified duplicate evidence. Weak search results or upload responses, successful publications, and unresolved targets keep the source task. Existing duplicates and unknown outcomes are excluded from the success count.
- Source downloads share the qB label `自动转种`. STARPT removes its temporary per-task tag only after preserving the verified qB instance identity in its task ledger. Existing tasks use the same verification before their temporary tags are cleaned up. Cleanup preserves user labels, media files, and torrent records. It can run with automatic transfers and scheduling off while the automation plugin is enabled.
- The administrator-only `GET /api/automation/download-options?downloader_id=...` returns the selected qB downloader's `default_save_path` and `categories: [{name,save_path}]`. A category's empty `save_path` means STARPT could not establish a usable configured directory for it. The endpoint also returns selectable qB names in `tags`. If the tag lookup fails, `tags_error` is set and existing choices, categories and paths remain usable. A category or directory lookup failure returns `categories_error` when qB tags are available. The settings field `target_tags` remains a comma-separated string.
- The automation rules accept `source_download_category` for newly added source tasks. The source directory uses the explicit `save_path`, or qB's default save path when left blank. Setting `source_use_category_path` to true selects the chosen category's configured directory. An execution resolves and freezes the effective directory before reserving source downloads. If the configured directory cannot be determined, the run fails before adding tasks. Target settings are independent and a blank `target_save_path` uses the source task's directory.
- For ZmPT batch runs, `batch_interval_seconds` is an integer from 0 to 2147483647, with a default of 0. After the current batch passes the existing continuation checks, the next scan waits that many seconds. The first batch starts without this delay. The run keeps the interval from its rule snapshot and persists the deadline across restarts. `GET /api/automation/runs` includes `next_batch_at` (Unix milliseconds) while a batch is waiting.
- The automation worker reuses usable screenshots and MediaInfo and fills missing fields from the verified downloaded video. Direct downloaders use the server's local files and the configured path mappings. Remote downloaders use the configured HTTPS pull client. For automatic local screenshots the worker uses mpv first and falls back to FFmpeg per frame. The selected subtitle, HDR processing, and screenshot validation remain part of the pipeline. Manual screenshot decisions remain authoritative. After a batch is processed, the run scans again until monthly publish capacity is filled or no eligible candidates remain.
- After three failed automatic media attempts the task enters `media_review`. The worker leaves its qB torrent and files in place, releases its pending publication slot, and lets the batch continue. The review feed exposes `review_kind: "media_review"`, a brief reason, and the exact source hash when available. `POST /api/automation/tasks/:id/retry` resets the media counter and resumes the same downloaded task under its original publication safeguards. Waiting for existing work or manual screenshot confirmation does not consume attempts.
- The Shanghai-month quota counts confirmed successful publications by source resource: a source resource counts once when at least one target publication is confirmed, even if it succeeds at multiple target sites. `quota.published` and `quota.count` both report this successful source-resource count; `quota.pending` reports reserved or unresolved slots. `quota.download_count` retains the former `quota.count` downloadable-reservation statistic, and `quota.bytes` is unchanged. Unknown target checks and confirmed existing torrents do not count as success. Size limits apply per torrent, alongside downloader free-space checks.
- `prefer_official` and `target_absent_priority` remain readable and writable for old clients. They are deprecated, returned for compatibility, and have no effect on the hard filters above.
- Candidate preview exposes eligibility and skip reasons. Candidate `size` is the complete torrent size in bytes; clients should display it in a human-readable unit. A UI toggle or an API patch cannot weaken these checks.
- The administrator Web task list at `GET /api/automation/tasks` includes a validated `source_detail_url` for rows with a reliable source site and detail ID. The URL omits credentials and query fields unrelated to identifying the torrent.
- The authenticated Web task list and review view provide `can_delete` for eligible source tasks. `DELETE /api/automation/tasks/:id` deletes the automation-managed source qB torrent and its files, and keeps the same automation record as `deleted`. A task that provably never added a source proceeds without contacting qB. The API checks the source ownership, active task leases, related target tasks, paths and shared files before any downloader write. An already-published target protects the source. Manual deletion checks the original private torrent, active qB file list and exclusive files on a mounted volume. After a confirmed deleteFiles request, the server verifies that qB no longer lists the hash and that the same storage contains neither the payload nor its .!qB variant. It then removes only the task's verified private .torrent copy and clears its path. The database retains download accounting and deduplication keys. HTTP 409 signals an unsafe or pending deletion. Retrying a pending request only checks the outcome. A missing qB entry alone cannot confirm removal.
- For manual deletion only, a literal trailing `.!qB` on an original torrent file name can match its completed name. The server strips one exact suffix from file names only for comparison. It requires complete qB progress, zero remaining bytes, and a one-to-one match of every completed qB file and on-disk name and size. It rejects ambiguous names, temporary variants and missing files. All ownership and sharing checks still apply.
- Deletion that awaits qB confirmation is retained as `deleting` (409). Subsequent requests check the existing result without sending another destructive request. Both states exclude the source from future automatic selection and downloads across months and targets, by source site and ID or known source hash. The legacy cancel APIs continue to stop tasks without touching downloader data.
- On qB, an automation-owned source starts with the `未转种` label. It becomes `正在转种` when migration preparation begins and `完成转种` after every target frozen for the source has reached confirmed seeding. Duplicate, failed, or unresolved targets do not qualify as completed. The worker updates the source labels after verifying its recorded qB identity and retains unrelated labels.
- `GET /api/automation/tasks?active=1` uses the administrator session and returns ongoing tasks for the workbench. `download_progress` is the latest qB fraction from 0 to 1 when available. Other phases use the task state and message.
- `GET /api/automation/tasks?review=1` returns a read-only review kind and the applicable source detail, maintenance, and verified target-detail links. The review kind distinguishes unknown source qB adds, missing target publication receipts, confirmed publications waiting for qB seeding checks, target duplicate checks, and pending screenshot review. Only the relevant source or target hash is exposed when qB needs to be checked. Historical or incomplete records can omit links.
- When the original qB add result is uncertain, the background worker reads the frozen downloader by the source hash. It adopts the existing source task only when its ownership, save path, original torrent metadata, and complete selected files match. The worker returns it to its original preparation or batch flow, where the current source restrictions and target rules still apply. Missing, incomplete, or mismatched qB evidence stays under review. A closed batch also stays under review. This readback never adds the source torrent.
- After a confirmed publication, STARPT adds the verified target torrent paused in qB, checks existing files, starts seeding once all files are complete, and completes the task when the expected tracker is online. The background worker periodically checks known target hashes after an ambiguous qB result. When it verifies the original complete source, matching payload and location, and an eligible existing target, it can request a bounded recheck and resume that target. It never adds a second target torrent or resubmits the publication from this recovery path. Missing targets, unresolved checks, and unknown publication receipts retain review evidence.
- Candidate rows include `detail_url` when their source profile provides a valid same-origin HTTP(S) detail address without credentials. The field may also be present on skipped rows so administrators can inspect the source reason.

## 首页任务与草稿媒体补全

`GET /api/migrate/task_monitor` 汇总候选预览、截图、媒体报告、批量获取、下载、发布、BDInfo 和自动化处理。首页和任务抽屉共用列表。候选预览在正在处理的条目与最终可选数量之间分别报告，短期操作结果保留至多 30 分钟和最近 60 条。当前飞牛 HTTPS 客户端回传整批截图结果，本机截图可以报告实际截取和上传的进度。

Web 管理员的 `POST /api/automation/preview` 接受后台扫描并立即返回 HTTP 202，响应为 `{success:true,job}`。相同规则的请求复用正在运行的任务，其他规则返回 HTTP 409 与当前 `job`。`GET /api/automation/preview` 返回 `{success:true,job,preview}`。任务包含 `id,status,message,progress_text,started_at,updated_at`，状态为 `running`、`succeeded` 或 `failed`，进程重启后 `job` 为 `null`，可重新发起。预览为 `null` 或 `{candidates,settings,previewed_at,source_digest?,target_digest?}`。完成时任务附带与成功快照对应的毫秒时间戳 `previewed_at`。空结果也会成功保存。关闭页面后扫描继续，失败或服务重启保留已有成功快照。快照只保存展示资料与站点配置摘要，不登记运行、不占月度额度。带选中候选的 `POST /api/automation/runs` 可以附加 `preview_source_site` 与 `preview_target_site` 绑定站点标识，并附加 `preview_source_digest` 与 `preview_target_digest` 绑定预览时的站点配置。标识或配置已变更时返回 409。入队依然按当前规则复查，包括预览和下载前的原生站点检查。已完整下载且资料齐备的任务发布到 NovaHD 时不再单独搜索目标站，直接提交并按站点回执判定：明确返回已存在记为重复且不计成功，确认发布成功才计数；上传结果不明确时进入待核对，不得盲目重试。其他目标站仍沿用当前发布前目标站检查。源 qB 任务仅在所有选中的目标站都明确确认重复时才自动移除，单目标同样适用；移除时保留下载文件。只要有成功、待发布、待核对、任一目标确认不存在或失败等其他结果，均不自动移除源任务。机器 API 的预览按原有只读协议返回即时结果。

`POST /api/migrate/refresh_mediainfo_async` 传入 `fill_missing: true` 时只为当前草稿返回报告，先复用完整报告或从简介提取，再尝试下载器与本地分析。此模式只返回结果供草稿回填。缺少 BDInfo 的蓝光原盘仍可使用原有的 MediaInfo「重新获取」入口。

`POST /api/migrate/maintenance/media_fill` 使用 Web 管理员认证。请求体为 `{"seeds":[{"hash":"…","torrent_id":"…","site_name":"…","downloader_id":"…"}]}`，下载器标识可选。每批最多 100 条，重复标识合并。返回 202 和 `task_id`、`task_key`、`total`，用 `task_key` 从任务监控匹配本次批次。同一时间只运行一批，重复提交返回 409。

批量补全只修改选中记录缺失的媒体字段。已有可用截图和媒体报告保留。MediaInfo 优先从简介提取，必要时核对相同哈希的已完成 qB 文件。新增视频截图须取得五张互异的有效 Pixhost 图片才会保存。截图和媒体报告各自检查并发写入，各自保存。此接口不会获取源站种子文件、添加 qB 任务或发布。任务进度为当前服务进程内的短期结果，已落库的项目在重启后仍可读取。

维护详情保存可在 `POST /api/migrate/update_db_seed_info` 附带 `maintenance_media_base`，包含打开草稿时的 `screenshots`、`screenshot_review_status` 和 `mediainfo`。未在草稿改动的媒体字段沿用最新数据库值。响应中的 `saved_maintenance_media` 返回最终保存的资料。


## 插件目录和可执行动作

原生管理员接口 `GET /api/plugins` 读取已加载的版本；只有 `POST /api/plugins/refresh` 重新扫描插件目录。返回 `{items,issues,metrics}`。ZIP/WASM 项带 `kind:"wasm"`、`enabled`、`fields`、`settings`、`actions` 和 `capabilities`。

- `PUT /api/plugins/{id}/enabled` 接受 `{enabled:bool}`，返回 `{plugin}`。ID `automation` 使用内置自动转种总开关。
- `PUT /api/plugins/{id}/settings` 接受 `{settings:{...}}`，按插件清单校验表单值。
- `POST /api/plugins/{id}/actions/{action}` 运行声明的 WASM 操作并返回 `{result:{message,blocks}}`。插件停用时返回 409。
- `GET /api/plugins/{id}/schedule` 读取定时计划；`PUT` 接受 `{enabled,action,interval_minutes}`。时间戳使用 Unix 秒。定时操作只引用已加载的插件，目录刷新和运行计划相互独立。

`tjupt-rss` 是北洋园外装包专用 ID。清单声明 `tjupt.feed` 和 `preview`、`status`、`trial`、`start`、`stop` 五个动作。WASM 接收所选动作并返回同名 `host_action`。宿主校验动作后调用原北洋园服务，返回对应 `/api/plugins/tjupt/feed/{action}` 的业务结构，包括配置视图、查询列表或试运行结果。凭据、设置、上传限速与循环时钟由原宿主管理。北洋园使用原 RSS 循环，独立 WASM 计划接口只适用于其他外装插件。

原 `/api/plugins/tjupt/feed/{action}` 兼容入口使用同一动作校验。紧急 `POST /api/plugins/tjupt/feed/stop` 可直接停止循环。移除或停用包时保留配置、台账和下载文件，启用包后通过 `start` 恢复循环。首次从内置版升级时，先安装并刷新外装包，再启动原规则。

现有 `/api/automation` 与 `/api/v1` 自动化接口保留。禁用内置自动转种插件后，手动及定时执行入口停止接受新的下载和发种操作；任务与预览读取继续可用。

## 下载器统计插件

`GET /api/plugins/downloader-summary/inventory` 需要管理员登录及已启用的下载器统计插件。省略 `downloader_id` 时只列出下载器的 ID、名称和启用状态。指定 ID 后，用 `dimension=category|tag|site|path|tracker|state` 读取分组，`refresh=1` 可主动刷新。成功响应的 `refreshed_at` 是快照的 Unix 秒。连接失败返回错误，汇总不会修改下载器任务或 STARPT 种子索引。

汇总和明细都支持组合筛选。`category`、`tag` 和 `tracker` 用汇总 `options` 返回的选项标识，`status` 用状态值，省略为全部。各筛选条件必须同时满足。`total` 是匹配任务的数量，`source_total` 是下载器快照中的任务总数。筛选为零时仍返回该下载器的完整选项。

展开明细时加 `details=1`、`group`（汇总返回的分组标识），并沿用相同筛选，可带 `page` 和 `page_size`。状态为 `seeding`、`downloading`、`paused`、`checking`、`queued`、`error` 或 `other`。明细每页默认 25 条、最多 50 条。Tracker 明细仅返回主机名。快照过期后须先刷新统计。

## 下载器设置摘要

`GET /api/settings` 返回的下载器对象提供只读布尔值 `password_configured`，用于在密码被隐去时判断是否已配置。保存设置时服务端忽略该字段。

下载器折叠卡片根据 `use_proxy` 显示位置。选择「远程」时由客户端处理截图与 MediaInfo，选择「本地」时由 STARPT 处理。旧版 `display_location` 不参与显示判断。

## 首页和做种检索布局

通过 `GET /api/ui_settings/home_layout` 或 `GET /api/ui_settings/sites_layout` 读取对应页面布局，使用同一路径的 `POST` 保存。布局对象包含 `columns`（1 或 2）、按优先级排列的 `order` 和隐藏模块列表 `hidden`。保存成功返回 `{"success":true}`，另一页面的布局及其他界面设置保留。

- 首页模块默认顺序为 `tasks`、`speed`、`traffic`、`downloaders`。
- 做种检索模块默认顺序为 `summary`、`site-chart`、`group-chart`、`site-stats`、`group-stats`、`local-scan`。

缺省为两列、默认顺序及显示所有模块。未知或重复的模块 ID 会被忽略，`order` 中未指定的模块按默认顺序补到末尾。保存时省略 `hidden` 会保留现有显示设置，传入空数组会重新显示全部模块。窄屏固定单列，沿用同一排序。

## 本地文件查询

`GET /api/local_query/downloaders_with_paths?video_only=1` 按下载器返回种子索引中的保存路径。每台下载器的 `indexed_count` 是显隐规则下有保存路径的任务数，在视频筛选前计数。保存路径的 `access_status` 为 `available`、`unavailable` 或 `remote`。本地目录不存在或容器无法访问时保留路径，标为 `unavailable`。远程目录要在扫描时核验。

同步调用已有的 `POST /api/refresh_data`，从启用的下载器读取种子清单并更新 STARPT 本地缓存。HTTP 200 仍须检查结果的 `success` 和 `stats.failed_downloaders`。直连 qB 的保存目录需以只读方式挂到 STARPT 容器内。若容器路径与 qB 返回路径不同，在下载器中配置映射。

管理员使用 `POST /api/local_query/scan?path=...&video_only=1` 扫描选定范围。省略 `path` 时扫描所选任务的保存目录。结果包含 `scan_summary`、`missing_files`、`orphaned_files`、`synced_torrents` 和 `scanned_at`。缺失、孤立和已找到的计数只覆盖完成核验的目录。总种子数是数据库中本次选中的任务数。

`scan_status` 为 `complete`、`partial` 或 `unverified`。详情 `scan_issues` 按目录返回 `path`、`downloader_name`、`status` 和 `message`。无可核验任务、客户端离线、目录不可访问、引用不完整或达到扫描限制时，该范围没有可用于计数的结果。`GET /api/local_query/scan/cache` 返回上次的扫描结果。

远程 qB 引用清单经已有 HTTPS 领单通道返回，只含哈希、保存路径和内容路径。媒体客户端只扫描白名单目录的顶层项目，返回缺失名称以及孤立文件的名称和体积。此流程不传输文件内容，也不提供删除操作。

## 种子资料维护

管理员调用 `POST /api/cross-seed-data/check` 检查已保存的种子资料。请求包含 `items` 数组，每项需要 `hash`、`torrent_id`、`site_name`，同批最多 100 项。响应包含 `checked`、`passed`、`failed` 和 `items`。每项返回同一标识、`passed` 和 `issues`。核对标题、海报、截图、简介、媒体信息以及已填写的标准字段和标签。截图待确认时列出缺项，通过时保存 `is_reviewed`。检查只读取已有资料、保存检查标记。

管理员调用 `POST /api/cross-seed-data/delete` 删除 STARPT 中的资料。列表发送包含三项标识的 `items` 数组，返回实际删除的 `deleted_count`。旧客户端仍可使用站点和种子 ID。删除范围限于 STARPT 的种子资料记录。

## 下载器记录复核

STARPT 启动后立即检查到期记录，之后每 5 分钟最多检查 50 个本地缓存未匹配的哈希，优先处理未核验和最久未检查的记录。未确认记录 15 分钟后可再次检查，已确认的记录 12 小时后可再次检查。任一启用下载器找到任务即视为存在。两次独立查询均明确缺失才归入待删除。读取失败、历史下载器无法核验或未知哈希保留未确认。后台任务只保存复核结果。

已有管理员接口 `POST /api/cross-seed-data/recheck-missing` 可以立即触发复核，与后台任务共用互斥控制。返回 `checked`、`found`、`pending_delete`、`unknown` 和 `remaining`。

`GET /api/cross-seed-data` 的 `seeding_status` 字段及同名过滤参数支持 `recorded`、`present`、`missing`、`unknown` 和 `pending_delete`。复核时间为 `seeding_checked_at`，单位为 Unix 毫秒。结果在下载器配置变化或满 24 小时后失效，缓存发现任务时优先显示当前记录。旧 `is_deleted` 字段仍表示缓存关联缺失。


## 蓝光原盘报告

单条种子维护使用 `GET /api/migrate/bdinfo_records?seed_id=...` 读取所选记录。`seed_id` 使用种子资料接口返回的标识，包括哈希、种子 ID 和站点。有效的已导入报告与已有 BDInfo 生成任务均可返回。无记录时 `data` 为空数组，无效标识返回 400。原来的不带 `seed_id` 的查询仍支持分页及状态筛选。打开报告只查询资料，重新获取需要用户点击。

单条维护打开记录时，`GET /api/migrate/get_db_seed_info` 可以传入 `hash` 与站点和种子 ID 一起查询。指定的记录不存在时返回 404。保存该条资料时，`POST /api/migrate/update_db_seed_info` 传入 `maintenance_target_hash` 更新同一条记录。资料已移除，或在本次保存的读写期间被其他操作更新时，返回 409。


### 自动转种月度扫描恢复

每月计划复用上海时区当月的唯一运行记录。源站或目标站读取出现临时网络错误、HTTP 429 或 5xx 且未取得可用候选时，记录本次失败，按 2、4、8、16、32、60 分钟退避，上限一小时。`GET /api/automation/runs` 的 `next_retry_at` 为下次重试的毫秒时间戳，`scan_retry_count` 为连续重试计数。恢复前核对启用状态、计划、站点声明、下载器及剩余发布名额。已登记的下载与发布按原台账推进。升级时只识别本月定时扫描中已有的临时读取错误和旧版明确写为“扫描结束，本月发布名额已满或已预留”的记录。已正常结束、手动运行或旧月份的计划不会重新选取资源。

当月按源资源记账。同一资源投往多个目标站只占一个名额。成功数达到上限时月度计划结束。已有成功和在途占位合计达到上限时，计划进入 `waiting_quota`，停止站点读取，等待原任务结算。名额空出后在原计划上核对当前开关、站点、下载器和规则再继续。过期扫描已经登记的半批仅交接原任务，跨月后不再为旧计划预留。手工执行 `POST /api/automation/runs`、`POST /api/v1/runs` 和别名 `POST /api/v1/tasks` 在没有空位时返回 HTTP 409，不创建扫描。只读预览仍然可用。指定 `selected_ids` 时只在原有列表范围内核对勾选的资源。

管理页可轮询 `GET /api/automation/runs?summary=1`，返回 `{success,runs,quota}`。摘要省略候选正文和内部快照。未指定参数的运行历史及机器接口保持原格式。

### 核对自动发布的未知结果

只有本地发布前检查明确拦截且从未放行上传时，才可确定请求没有发送。超时、断连、重启或缺少可信回执的上传保持待核对，禁止自动重发。找到目标站的本人发布记录后，继续使用原有的 `reconcile` 入口核对详情链接。

`GET /api/automation/tasks?review=1` 的 `can_confirm_unpublished` 标记仅适用于已尝试、队列失败、未发现目标链接或做种凭证的待核对项。管理员核对目标站后，可用管理页登录态提交 `POST /api/automation/tasks/:id/confirm-unpublished`，JSON 为 `{"confirmed":true,"updated_at":<列表中的毫秒时间戳>}`。没有明确确认或时间戳无效返回 HTTP 400。任务已变更、租约在用、已有结果证据或重复确认返回 HTTP 409。成功返回 HTTP 200，保留原尝试标记、队列和下载记录，并将该条结案为未发布。接口本身不发起下载、重传或删除。名额按整组源资源重新计算，原有月度计划可能选取其他资源。

## 自动转种待发布与月度清理（v1.2.36）

- GET /api/automation/tasks?publish_pending=1 与 preview=1 使用相同的源组口径。仍有自动执行中的目标，或至少有一站发布成功且尚有未成功的目标时计入。仅失败、取消、重复、待人工核对或分类跳过的组不计入。各站状态保持独立。
- 管理页 GET /api/automation/monthly-cleanup 只读返回 settings 和 rows。每组最近一条记录包含 id、title、month、state、message、updated_at。skipped 表示跳过，unknown 表示删除请求未确认且禁止自动重发，checking 表示已接收等待回读，archived 表示已归档。
- PUT 同一路径完整提交 enabled、min_seed_days（1 至 3650 整数，默认 30）、protected_sites（站点 ID 数组）、updated_at（读取时的毫秒版本）。开启、降低天数或缩小保留范围还需 confirmed=true。缺字段、未知字段或未确认返回 400，版本冲突返回 409。启用起始月 start_month 由服务端按上海时间生成。开关默认关闭，读取及保存均不触发删除。此设置不向机器端开放。
- 归档保留发布回执、月度配额、源站防重及原任务关联。插件列表隐藏归档任务，月度清理记录仍可查。无手动执行或批量重发接口。

v1.2.40 的北洋园清理仅在离线核验 qB 导出内容时兼容只有 `announce-list` 的私有种子，各层地址必须全部通过站点校验。历史任务可在服务端按哈希、添加时间及已确认范围补记原保存目录。前端不能指定此例外，范围变更后旧凭证失效。
