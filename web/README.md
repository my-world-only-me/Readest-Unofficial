# Web 版（预留）

此处用于安置 Readest 的 Web 版构建。目前为空。

Web 版与桌面版共用同一份 `client/recipe/` 补丁，差别在构建目标：Web 版不需要
Tauri，取而代之的是一个 Next.js 服务器或静态导出。

## 要纳入时需要想清楚的三件事

**1. 前端构建与 API 源可以分离。**
桌面版把前端嵌进二进制；Web 版两者分开部署，用户可能把前端放在 A 域名、API 放在
B 域名。补丁里的 `getRuntimeConfig()` 已经处理了前者（`client/recipe/tools/unlock.mjs`
的 `patchServerUrlSetting`），但跨域名时需要正确的 CORS 与 cookie 设置 —— 服务端
已有 CORS 中间件，来源清单要跟着改。

**2. AGPL 第 13 条在 Web 版上更直接。**
桌面版的分发触发开源义务；Web 版对外提供联网服务本身就是触发条件。这意味着
Web 构建的产物若被公开访问，修改后的源码就必须可获取。补丁开源在这里，但要确保
发布流程附带 `unlock.patch`。

**3. 上游的 Web 部署方式会变。**
readest/readest 的 Web 版走 Cloudflare Workers（见其 `vercel-merge.yml`、
`upload-to-r2.yml` 等工作流）。自托管不需要这些，但前端里对官方 CDN 的引用
（字体、封面）需要改指自己的服务器 —— 否则离线环境会一直等超时。

## 现状

未开始。加进来之前先确认 `client/recipe/tools/unlock.mjs` 里哪些补丁是 Tauri 专属
（`patchTauriConfig`、`patchAndroidUpdaterKeys`、`patchIos*`），Web 构建要跳过它们。
