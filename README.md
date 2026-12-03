# Readest Unofficial

Readest 的非官方自托管套装：一个 Go 同步服务端，加上把它接进客户端的构建补丁。

## 声明

**非官方，且不含原版代码。**

本仓库不是 Readest 的 fork，也不包含 Readest 的任何源代码、二进制或专有资源：

- [`server/`](server/) 是**独立编写的 Go 实现**。它只对齐客户端既有的 API 契约
  （HTTP 端点、JWT 结构、数据格式），`go.mod` 里没有对 Readest 的任何依赖。
- [`client/recipe/`](client/recipe/) 是**构建配方**，不是源码树。里面只有补丁脚本，
  没有 `.ts`/`.tsx`。每次构建都从上游 tag 现拉源码、打补丁、编译，改了什么随发布
  附带 `unlock.patch`，始终可读。

与 Readest 的作者、维护者及其组织无隶属、授权或合作关系，未使用其名称、商标或
品牌作背书。详见 [`server/NOTICE`](server/NOTICE)。

## 上游

需要区分两类上游：一份提供源码，一份提供本项目的实现基础。

### 官方源码

| 项目 | 用途 | 协议 |
|---|---|---|
| [readest/readest](https://github.com/readest/readest) | 客户端源码。构建时按 tag 拉取，打补丁前不修改 | AGPL-3.0 |
| [hirofumo/readest-unlocked](https://github.com/hirofumo/readest-unlocked) | 客户端配方的来源。`client/recipe/` 基于它，已改为跟随自托管服务器而非无条件解锁 | AGPL-3.0 |

### 本项目自身的上游

| 项目 | 用途 | 协议 |
|---|---|---|
| [ywz626/readest-selfhosted](https://github.com/ywz626/readest-selfhosted) | `server/` 的来源。自建同步服务端的原始实现 | AGPL-3.0 |
| [hirofumo/readest-unlocked](https://github.com/hirofumo/readest-unlocked) | `client/recipe/` 的来源，构建配方 | AGPL-3.0 |

`server/` 直接派生自 ywz626 的实现；`client/recipe/` 直接派生自 hirofumo 的配方。
两者都是**第三方项目，不是 Readest 官方**，也与本仓库的维护者无隶属关系。

本仓库同样以 **AGPL-3.0** 发布，见 [`server/LICENSE`](server/LICENSE)。

### 为什么是 AGPL 而非更宽松的协议

`client/recipe/` 派生自 AGPL-3.0 项目，而它产出的构建是 Readest 的修改版。AGPL 第 13
条要求：若把修改版作为网络服务提供，须向使用者提供对应源码。因此：

- 补丁本身开源在这里；
- 每次发布的 `unlock.patch` 是相对上游 tag 的完整 diff；
- 你若自行修改客户端并对外提供联网服务，同样需要开源你的修改。

## 迁移状态

| 组件 | 来源 | 状态 |
|---|---|---|
| `server/` | readest-selfhosted | 已迁入，构建与测试通过 |
| `client/recipe/` | readest-unlocked | 已迁入，路径引用已调整 |
| `web/` | — | 预留，未开始 |

旧仓库保留到本仓库的构建流程验证通过为止，之后归档。

## 组成

| 目录 | 内容 |
|---|---|
| [`server/`](server/) | Go 同步服务端。单二进制，SQLite 或 PostgreSQL，本地磁盘或 S3 |
| [`client/recipe/`](client/recipe/) | 客户端构建补丁 |
| [`web/`](web/) | Web 版预留位置 |

两半放在同一个仓库，是因为它们必须一起改：服务端新增的端点若没有客户端补丁去用，
就等于没做；客户端补丁依赖的端点若服务端不提供，登录页就是死路。

## 服务端

```bash
cd server
cp .env.example .env      # 至少填 JWT_SECRET
docker compose up -d      # 默认 sqlite + 本地磁盘
```

镜像由 [`.github/workflows/sync-server-image.yml`](.github/workflows/sync-server-image.yml)
构建并推到 GHCR。完整配置见 [`server/README.md`](server/README.md)。

## 客户端构建

从上游 tag 拉源码，在 `client/recipe/tools/` 里打补丁，然后编译。

发布由 [`.github/workflows/build-unlocked.yml`](.github/workflows/build-unlocked.yml)
驱动，当前只构建 Windows x64 与 Android arm64-v8a（`replace` 家族）。

补丁的功能面：

- 付费闸门跟随已连接的自托管服务器，而不是无条件放开——指向官方服务时行为与官方版一致
- Settings 里新增「自托管」入口，把应用指向自己的服务器

登录通道由服务端决定：`/auth/v1/authorize` 对未配置的 provider 降级到通用 OIDC，
所以客户端那四个固定按钮在自托管实例上都能走通，客户端无需改动。

## 发布前需要配置

仓库变量与密钥（Settings → Secrets and variables → Actions）：

| 名称 | 类型 | 用途 |
|---|---|---|
| `READEST_UNLOCKED_UPDATER_PUBKEY` | Variable | Tauri 更新器公钥（**整个 .pub 文件的 base64**） |
| `READEST_COEXIST_IDENTIFIER` | Variable | 并存版应用 ID，默认按 owner 推导 |
| `TAURI_SIGNING_PRIVATE_KEY` | Secret | 更新签名私钥（**整个 .key 文件的 base64**） |
| `TAURI_SIGNING_PRIVATE_KEY_PASSWORD` | Secret | 上面私钥的口令 |
| `ANDROID_KEY_ALIAS` | Secret | 安卓密钥别名 |
| `ANDROID_KEY_PASSWORD` | Secret | 安卓密钥口令 |
| `ANDROID_KEY_BASE64` | Secret | 整个 keystore 的 base64；不配则跳过安卓 |

生成 Tauri 密钥对：

```bash
cd server
go run gensignkey.go readest-unlocked.key
go run checkkey.go readest-unlocked.key '<password>'   # 必须输出 checksum verified
```

`gensignkey.go` 按 rust-minisign 的真实布局写 158 字节的密钥容器（`Ed`/`Sc`/`B2`，
XOR 掩码由 scrypt 派生）。`checkkey.go` 用同一套规则反向验证——**别跳这一步**：
格式错的密钥能生成、能自测通过，只在 CI 签名时报 "Wrong password"。

## 许可

AGPL-3.0，见 [`server/LICENSE`](server/LICENSE)。
