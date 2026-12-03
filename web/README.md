# Web 版

打上本项目补丁的 Readest Web 版镜像。与桌面版共用同一套思路，但构建链完全独立。

## 产物

```
ghcr.io/my-world-only-me/readest-unofficial-web:latest
ghcr.io/my-world-only-me/readest-unofficial-web:v0.12.26
ghcr.io/my-world-only-me/readest-unofficial-web:sha-<commit>
```

多架构：`linux/amd64` + `linux/arm64`。

## 部署

镜像自带 Node 运行时，入口是 Next 的 standalone `server.js`，不需要额外的 web 服务器。

```bash
docker run -d --name readest-web \
  -p 3000:3000 \
  -e SELF_HOSTED=true \
  ghcr.io/my-world-only-me/readest-unofficial-web:latest
```

用 compose：

```yaml
services:
  readest-web:
    image: ghcr.io/my-world-only-me/readest-unofficial-web:latest
    restart: unless-stopped
    ports:
      - '3000:3000'
    environment:
      SELF_HOSTED: 'true'
```

反向代理到 3000 即可。注意 Web 版前端会调 `<后端>/api/*` 与 `/auth/v1/*`，
如果前端和后端不同源，参阅下面的「跨源」。

## 构建

镜像由 [`.github/workflows/build-web-image.yml`](../.github/workflows/build-web-image.yml)
构建：clone 上游 tag → 把 `client/recipe` 放进源码树的 `.recipe/` → `docker build`。

本地复现：

```bash
git clone --depth 1 --branch v0.12.26 \
  https://github.com/readest/readest.git src
cd src && git submodule update --init packages/foliate-js packages/simplecc-wasm && cd ..

cp -r Readest-Unofficial/client/recipe src/.recipe
cp Readest-Unofficial/.dockerignore.web src/.dockerignore

docker build -f src/.recipe/Dockerfile.web -t readest-web src
```

首次约 70 分钟（双架构、无缓存）。工作流用 `cache-from: type=gha`，后续增量构建快得多。

## 补丁与桌面版的差异

Web 用 [`client/recipe/tools/unlock-web.mjs`](../client/recipe/tools/unlock-web.mjs)，
**不是**桌面版的 `unlock.mjs`。后者 10 个补丁里 5 个是 Tauri/iOS/Android 专属，
在 Web 构建里找不到目标文件。

Web 实际应用 5 个：

| 补丁 | 作用 |
|---|---|
| `patchAccessModule` | 付费闸门交由自托管服务器决定 |
| `patchAppConstants` | 更新检查指向本项目的 manifest |
| `patchCosmeticUi` | 隐藏升级徽标 |
| `patchServerUrlSetting` | Settings 里的「自托管」入口 |
| `patchTranslations` | 中英文文案 |

### 环境变量必须走 build-args

这一点容易踩：`build-web` 是 `dotenv -e .env.web -- next build`，只显式加载
`.env.web`；而上游 `.dockerignore` 排除了 `.env*.local`。**所以写 `.env.local`
对镜像无效**，必须用 Dockerfile 的 ARG/ENV：

```
NEXT_PUBLIC_APP_PLATFORM=web
NEXT_PUBLIC_SELF_HOSTED=true
SELF_HOSTED=true
```

`NEXT_PUBLIC_*` 会在 `next build` 时内联进前端产物，改它们等于改了镜像内容，
因此是构建参数而非运行时环境变量。运行时能改的只有 `SELF_HOSTED`。

### 配额不要内联

**不要传 `NEXT_PUBLIC_STORAGE_FIXED_QUOTA` / `NEXT_PUBLIC_TRANSLATION_FIXED_QUOTA`。**

配额只应来自服务端。两端的取数路径不同：

| 平台 | `getRuntimeConfig()` | 配额来源 |
|---|---|---|
| 桌面 / 安卓 | 恒为 `undefined`（平台守卫） | JWT 的 `storage_usage_bytes` + 服务端 `QUOTA_BYTES` |
| 网页 | 有值（来自 `runtime-config.js`） | 同左，**除非**配置里带了固定配额 |

`access.ts` 里是 `fixedQuota || DEFAULT_STORAGE_QUOTA[plan]` —— 固定值一旦存在就
盖掉真实配额。内联过 `53687091200` 的镜像，同一个账号在桌面端显示服务端的
20 GB、在网页版显示 50 GB，超出真实配额后前端还以为有空间。

曾经踩过：构建参数里写了这两个值，运行时再用环境变量清空**无效**（`NEXT_PUBLIC_*`
已经内联成字面量），只能重新构建。

## 跨源

前端与后端不同源时需要注意：

- 服务端已有 CORS 中间件，来源清单要加上前端域名
- cookie 的 `SameSite` 需要相应放宽，否则 OAuth 回调拿不到会话
- 最省事的做法是同域反代：`/api/*` 和 `/auth/v1/*` 与前端同源

补丁里的 `getRuntimeConfig()` 已支持运行时切换后端地址（Settings → 自定义 →
自托管），所以同一个镜像可以指向不同后端，不必重新构建。

## AGPL 第 13 条

桌面版靠分发触发开源义务；Web 版**对外提供联网服务本身就是触发条件**。若把这个
镜像公开给他人访问，修改后的源码必须可获取。补丁开源在本仓库，每次发布的
Dockerfile 与补丁脚本也在，满足要求。

## Cloudflare Workers（未做）

上游的 Web 版走 Cloudflare Workers（`@opennextjs/cloudflare`），产出的是 Worker
bundle 而不是容器，构建链与这里完全不同：

```bash
pnpm build-web          # 不带 BUILD_STANDALONE
npx open-next build
wrangler deploy
```

可复用的是 `unlock-web.mjs` 这一步；其余全部要另写。`next.config.mjs` 里
`output: 'standalone'` 由 `BUILD_STANDALONE` 控制，Workers 构建不设它即可。

## 已验证 / 未验证

已验证：

- 补丁脚本在完整上游检出上跑通，15 条日志全部成功，二次运行幂等
- 镜像构建成功，amd64 + arm64 双架构，digest 已生成
- 桌面版 `unlock.mjs` 与 `verify.mjs` 未改动，不受影响

未验证：

- 实际拉取并运行镜像（构建日志确认推送成功，但未做 `docker pull` 实测）
- 浏览器里的功能回归（登录、同步、书库）
- 跨源部署下的 cookie 行为
