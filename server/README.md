# Readest 自建云同步服务端（非官方）

> ⚠️ **独立实现，与 Readest 原作者无关。** 本项目是一个兼容 [Readest](https://readest.com) 客户端同步 API 的**自建服务端**，不包含 Readest 客户端的任何源代码，亦未使用其商标。Readest 客户端为 AGPL-3.0，若你修改并对外发布联网使用的客户端，须遵守 AGPL 义务（见下文「客户端改动」）。

一个零外部依赖（默认 SQLite + 本地磁盘）的 Go 单二进制同步服务端，用于自建跨设备同步：

- **多账号**：邮箱 + 密码登录（PBKDF2-SHA256），每个账号一份独立数据；可选 GitHub / Google / 通用 OIDC 登录
- 书籍 / 标注 / 配置 / 统计的增量同步（对齐官方 `/api/sync`、`/api/sync/replicas` 契约）
- 书籍文件云存储（`/api/storage/*`），按账号隔离
- AI 翻译代理（DeepL / Yandex）、Edge TTS 朗读代理、Open Library 元数据搜索

后端可插拔：**SQLite ↔ PostgreSQL**，**本地磁盘 ↔ S3/MinIO**，切换**仅改环境变量**，无需改代码。

---

## 一键部署（Docker Compose）

```bash
cd readest-sync-server
cp .env.example .env
# 编辑 .env：至少填写 JWT_SECRET
docker compose up -d --build
```

默认组合（`sqlite` + `local`）即可运行，访问 `http://localhost:8080`。

启动后**创建第一个账号**（部署里还没有任何账号时可用，之后自动关闭）：

```bash
curl -X POST http://localhost:8080/api/auth/claim \
  -H 'Content-Type: application/json' \
  -d '{"email":"you@example.com","password":"at-least-8-chars"}'
```

再给其他人开号：把 `ALLOW_REGISTRATION=true` 打开让他们自助注册，或让他们走 OAuth 登录。
> 老版本的 `AUTH_CODE` 静态登录码已移除。数据库里没有账号的用户升级后，按上面的 claim 流程建号即可；原先那份数据属于 `owner` 命名空间，需要的话可以手工把 `user_id` 改成新账号 id。

### 生产部署（PostgreSQL + MinIO）

编辑 `.env` 同时启用两个后端（需配套）：

```ini
METADATA_BACKEND=postgres
METADATA_DSN=postgres://readest:readest@postgres:5432/readest?sslmode=disable
STORAGE_KIND=s3
S3_ENDPOINT=http://minio:9000
S3_BUCKET=readest
S3_ACCESS_KEY=minioadmin
S3_SECRET_KEY=minioadmin
S3_REGION=us-east-1
S3_USE_PATH_STYLE=true
```

然后启动对应服务：

```bash
docker compose --profile postgres --profile minio up -d --build
```

> compose 通过 `env_file: .env` 注入变量；是否启动 postgres/minio 由 `--profile` 决定，后端类型仍由 `.env` 的 `METADATA_BACKEND`/`STORAGE_KIND` 决定，二者需配套。

---

## 本地快速启动（不用 Docker）

```bash
cd readest-sync-server
go mod tidy
JWT_SECRET=$(openssl rand -hex 32) go run .
```

`OPENSSL` 不可用也可用任意 32 字节十六进制串。

---

## 账号与多用户

每个账号是**一份独立数据**：书籍、标注、配置、统计、replica、上传文件全部按 `user_id` 隔离（`/api/storage/blob` 之外的跨账号访问返回 403）。

| 端点 | 说明 |
|------|------|
| `POST /api/auth` | `{email,password}` → `{access_token, token_type, user}`；`/api/auth/login` 同义 |
| `POST /api/auth/register` | 自助注册；需 `ALLOW_REGISTRATION=true` |
| `POST /api/auth/claim` | 仅当部署内**没有**任何账号时可用，之后返回 409 |
| `GET /api/auth/config` | `{needsSetup, allowRegistration}`，供登录页判断该显示注册还是登录 |
| `GET /api/auth/me` | 当前账号 + 已绑定身份（需登录） |
| `POST /api/auth/password` | `{currentPassword,newPassword}`，需重输当前密码 |
| `DELETE /api/auth/account` | `{password}`，删除账号及其全部数据 |

设计要点：

- 密码用 **PBKDF2-SHA256**（默认 60 万轮，随机 16 字节盐），凭据字符串自带算法与轮数，日后可无痛提高强度。
- 登录失败**不区分**「账号不存在」与「密码错误」，两者响应字节一致，避免被用来枚举账号。
- 连续 3 次失败锁定该设备/IP 15 分钟（`429` + `Retry-After`）。
- 改密码、删账号都要求**重输密码**：仅持有一个未锁屏的会话不足以毁掉书库。
- 删账号在一个事务里清空该 `user_id` 的全部行；**上传的文件**不在事务内，需另行删除 `LOCAL_ROOT/<user_id>/`（或 S3 对应前缀）。
- JWT 的 `sub` 就是账号 id。账号被删除后，其未过期的 token 会在 `/api/auth/me` 等需要账号的端点被拒（`401 account no longer exists`）。

> **从旧版本升级**：`AUTH_CODE` 已移除。旧数据的 `user_id` 是 `owner`，新账号的 id 形如 `u_<hex>`。要接管旧数据，把各表里 `user_id='owner'` 改成新账号 id，并把 `LOCAL_ROOT/owner/` 重命名为 `LOCAL_ROOT/<新id>/`。

---

## 客户端改动（让自建服务端真正可用）

在 `apps/readest-app/` 开启自建模式：复制 `.env.server.example` 为 `.env.server`，设 `NEXT_PUBLIC_SELFHOSTED=1` 并配置 `NEXT_PUBLIC_API_BASE_URL`（指向本服务端，如 `https://sync.example.com`），然后 `pnpm dev-server` / `build-server` / `start-server` 启动。客户端会：

- 用登录表单调用 `POST /api/auth`（邮箱 + 密码）拿 JWT，或走 OAuth2 流程；
- token 存 `localStorage['token']`，`sub` 作为用户标识；
- 同步/存储/代理请求自动带上 `Authorization: Bearer <jwt>`；
- 不依赖 Supabase（官方 Supabase 路径在 `NEXT_PUBLIC_SELFHOSTED != 1` 时完整保留）。

涉及文件：`src/services/selfhostedAuth.ts`、`src/utils/supabase.ts`、`src/utils/access.ts`、`src/helpers/auth.ts`、`src/app/auth/components/EmailPasswordAuth.tsx`。

> 客户端目前把两个输入框当作「登录码」提交。服务端现在按**邮箱 + 密码**校验，因此这两栏要填真实邮箱与密码；注册/claim 需由客户端调用上面新增的端点（本次只改服务端，客户端后续接入）。

---

## API 契约摘要

除 `/api/auth*` 外，所有端点需在头带 `Authorization: Bearer <jwt>`。

| 端点 | 说明 |
|------|------|
| `POST /api/auth` | `{email,password}` → `{access_token, token_type, user}` |
| `POST /api/auth/register` | 自助注册（需开启） |
| `POST /api/auth/claim` | 认领空白部署（仅首个账号） |
| `GET /api/auth/config` | 登录页所需的部署状态 |
| `GET /api/auth/me` | 当前账号（需登录） |
| `POST /api/auth/password` | 改密码（需登录） |
| `DELETE /api/auth/account` | 删账号（需登录） |
| `GET /api/auth/oauth/providers` | 列出已启用的 OAuth provider |
| `GET /api/auth/oauth/{provider}/start` | 发起 OAuth2 授权码流程（浏览器跳转） |
| `GET /api/auth/oauth/{provider}/callback` | provider 回调，签发本服务 JWT |
| `GET/POST /api/sync` | 增量拉取 / 推送（books/notes/configs/stats） |
| `GET/POST /api/sync/replicas` | replica 拉取 / 推送 / 批量游标 |
| `GET/POST/DELETE /api/sync/replica-keys` | 加密 salt 信封管理 |
| `POST /api/storage/upload` | 申请上传 URL |
| `GET/POST /api/storage/download` | 单文件 / 批量下载 URL |
| `GET/DELETE /api/storage/list` `/stats` `/delete` `/purge` | 文件管理 |
| `PUT/GET /api/storage/blob/*` | 实际上传/下载文件本体 |
| `POST /api/deepl/translate` | DeepL 翻译（含 mock 降级） |
| `POST/GET /api/yandex-translate` | Yandex 免费翻译 |
| `GET/POST /api/tts/edge` | Edge TTS 朗读（列 voices / 合成音频） |
| `GET/POST /api/metadata/search` | 书籍元数据搜索（数据源可配置） |
| `GET/DELETE /api/auth/sessions` | 已登录设备列表 / 退出指定设备 |
| `POST /api/auth/profile` | 改昵称与头像 |
| `POST /api/auth/device/code` | 设备码登录：申请码（**匿名**，设备还没有 token） |
| `POST /api/auth/device/approve` | 设备码登录：业主审批 `{user_code}`（**需登录**） |
| `POST /api/auth/device/token` | 设备码登录：轮询取 token（**匿名**，单次使用） |
| `GET/POST /api/send/address` `/senders` `/inbox` | Send to Readest（见下方说明） |
| `GET /api/send/fetch-url?url=` | 抓取远端文章 HTML 供客户端解析（含 SSRF 防护） |
| `POST /api/share/create` 等 `/api/share/*` | 分享书籍（签名下载链接） |
| `GET /s/*` | 分享落地页（收件人打开的页面） |
| `GET /api/opds/proxy?url=` | OPDS 目录代理（含 SSRF 防护） |
| `POST /api/kosync` | KOReader 进度同步转发 |
| `POST /api/ai/chat` | AI 助手（需 `AI_BASE_URL`） |
| `POST /api/ai/embed` | 语义搜索的嵌入向量（需 `AI_BASE_URL`） |
| `POST /api/azure-translate` | Azure 翻译（需 `AZURE_TRANSLATE_KEY`） |
| `POST /api/stats/compact` `/restore` | 统计归档：本部署不做，返回 503/409 |

错误响应体：`{ "error": "...", "code": "AUTH|QUOTA_EXCEEDED|CLOCK_SKEW|VALIDATION|CONFLICT|SERVER|UNKNOWN_KIND|UNSUPPORTED_ALG|LOCKED" }`。

### 可选能力与降级行为

以下端点**始终注册**，但未配置依赖时返回 `503` 并说明缺什么，而不是静默失败或 404：

| 端点 | 依赖 | 未配置时 |
|---|---|---|
| `/api/ai/chat` | `AI_BASE_URL`（+ `AI_API_KEY`） | 503；用户自带的 `apiKey` 优先于服务端 |
| `/api/ai/embed` | 同上（可选 `AI_EMBED_MODEL`） | 503；单个文本同时返回 `embedding` 与 `embeddings` |
| `/api/azure-translate` | `AZURE_TRANSLATE_KEY` | 503 |
| `/api/tts/readest/*` | 上游 GPU 合成服务 | 503（Edge TTS 仍可用） |
| `/api/send/senders` 增删 | `SEND_ADDRESS_DOMAIN` + 收信服务 | 501 |
| `/api/stats/compact` | 对象存储 | 503 / 409 |
| `/api/stripe/check` | `STRIPE_CHECK_TOKEN` | 503 `{"disabled":true}` |
| `/api/gift/reconcile` | `GIFT_RECONCILE_TOKEN` | 503 `{"disabled":true}`；token 不符 401 |

自建部署没有商店，因此计费两项**只做了预留**：闸门形态与上游一致（未配置 503、
token 不符 401），但**不会授予任何权益**——把账号静默标成已付费比直接报错更糟。

**需要外部基础设施、本服务不提供的能力**：Readest Voice（`/api/tts/readest/*`，
需 GPU 合成服务）、收信（Send to Readest 的邮件投递）、支付。
**不属于后端职责**：BookOrbit、Grimmory、Hardcover、Notion、CrossPoint 等
第三方连接器——那是客户端连外部服务，不是同步服务端的事。

**账号来源**：`AUTH_SOURCE=local`（默认）只用本机账号；`typecho` 额外接受博客账号密码。
Typecho 没有 OIDC，因此实现方式是读取其用户表并校验 PHPass `$P$` 哈希。
它是**开关而非迁移**：切回 `local` 后账号与书库全部保留，只是不再接受博客密码。

### 翻译额度（服务端强制）

客户端自己数翻译字数，存在浏览器 localStorage 里——用户清一下就归零，服务端也看不见。
因此每日额度（`pro` = 500K 字符）在客户端只是**提示**。

本服务端在 `/api/deepl/translate` 与 `/api/azure-translate` 上真正计数：

- 按账号 + UTC 日期记录字符数，超限返回 `429`（`Retry-After` 已给出）。
- 计数是**先计后做**：请求被允许但上游失败，字符仍计入。这个方向是保守的，
  反过来会让客户端白烧一次 provider 额度却不算数。
- 按**字符**而非字节计数，中文不会被算成 3 倍。
- 记账失败时**放行**而不是报配额超限——数据库抖动不该让翻译全体不可用。
- 未配置流量存储时同样放行，已有部署升级后不会突然失效。

额度：`TRANSLATION_FIXED_QUOTA` 有值时对所有账号生效（与上游同名变量），
否则按套餐查表，与客户端 `constants.ts:DEFAULT_DAILY_TRANSLATION_QUOTA` 一致：

| 套餐 | 每日字符 |
|---|---|
| `free` | 10 K |
| `plus` | 100 K |
| `pro` | 500 K |
| `purchase` | 0（不允许翻译） |

> 变量同名但**含义不同**：上游的 `TRANSLATION_FIXED_QUOTA` 由客户端在自己的进程里
> 读取，服务端改它客户端读不到。这里的值由本服务端执行，才是真正能挡住的限额。

### 设备码登录（RFC 8628）

无键盘设备（KOReader 输码、Readest 扫码、CrossPoint 卡片）用它登录：

1. 设备 `POST /api/auth/device/code` → 拿到 `device_code`（自己留着）和 `user_code`（显示给人看）
2. 人在已登录的浏览器里打开 `verification_uri`，输入 `user_code` 审批
3. 设备 `POST /api/auth/device/token` 轮询，拿到与密码登录同形的 token

安全要点：只存 `device_code` 的摘要（库被读也换不出 token）；`user_code` 只含辅音，
不会拼出单词、误读也能用；审批后**认领即删除**，并发轮询只有一个能拿到 token；
`approve` 要求已登录会话，否则看到屏幕上那串码的人就能冒领。

> 路由挂载位置很关键：`code` 与 `token` 必须**匿名可访问**（设备还没有 token 才调用
> 它们），把三条一起放进认证组会让整个流程 401。`routes_test.go` 断言了这个边界。

### `GET /api/sync` 的查询参数

与官方服务端一致：

- `since`（必填）epoch 毫秒。
- `type`：`books` / `configs` / `notes` / `stats`；**省略则四类全返回**。
- `book` / `meta_hash`：只拉一本书（阅读器打开某本书前用）。
- `limit`：分页大小（books 与 stat_pages 生效，末页按同时间戳补齐）。

`POST /api/sync` 返回服务端落库后的权威记录（`{books,notes,configs}`），客户端据此校正落败的写入。

---

## OAuth2 登录（可选）

服务端可以充当 **OAuth2 客户端**，对接 GitHub / Google / 通用 OIDC。开启后它做的事和登录码完全一样：签发同一个 HS256 JWT，因此**客户端不需要任何改动**就能接受 OAuth 会话。

```ini
PUBLIC_BASE_URL=https://sync.example.com

OAUTH_GITHUB_CLIENT_ID=...
OAUTH_GITHUB_CLIENT_SECRET=...
OAUTH_GITHUB_REDIRECT_URL=https://sync.example.com/api/auth/oauth/github/callback
# 可选：只允许这些账号
OAUTH_GITHUB_ALLOWED_USERS=me@example.com
```

回调地址必须与 provider 后台登记的一字不差。通用 OIDC 只需额外给 `OAUTH_OIDC_ISSUER_URL`，端点由 `.well-known/openid-configuration` 自动发现。

流程：

1. 访问 `/api/auth/oauth/github/start?redirect=/library`
2. 跳到 provider 授权页（PKCE S256 + 单次 state，10 分钟过期）
3. 回到 `/api/auth/oauth/github/callback`
4. 签发 JWT，以 **URL fragment** 跳回 `redirect`（fragment 不会发给服务端、也不进 Referer）

`redirect` 只接受同源路径（`/...`）或 `readest://` 深链，其他一律忽略，避免登录链接被用来做开放重定向。

认证后 JWT 的 `sub` 是 `"<provider>:<provider 用户 id>"`。**换 provider 等于换一份数据**：不同 provider 之间不共享书库，同一部署上不要混用。

需要 `?format=json` 时回调直接返回 `{access_token, token_type, email}`，供自己驱动流程的客户端使用。

> 单副本部署下 state 存在内存里。多副本部署需要把 `internal/oauth/state.go` 换成共享存储（Redis 等），否则流程可能在两次请求间落到不同实例而失败。

---

## 构建

```bash
go build -o readest-sync .   # CGO 已关闭，modernc/sqlite 纯 Go，镜像可移植
```

---

## 许可证

本项目以 **AGPL-3.0** 发布。服务端为独立实现，不含 Readest 原代码。若你修改客户端并对外提供联网服务，须按 AGPL-3.0 开源你的修改。详见 `LICENSE` 与 `NOTICE`。
