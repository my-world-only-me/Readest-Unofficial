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

### 官方源码

| 项目 | 用途 | 协议 |
|---|---|---|
| [readest/readest](https://github.com/readest/readest) | 客户端源码。构建时按 tag 拉取，打补丁前不修改 | AGPL-3.0 |

### 项目上游

| 项目 | 用途 | 协议 |
|---|---|---|
| [ywz626/readest-selfhosted](https://github.com/ywz626/readest-selfhosted) | `server/` 的来源。自建同步服务端的原始实现 | AGPL-3.0 |
| [hirofumo/readest-unlocked](https://github.com/hirofumo/readest-unlocked) | `client/recipe/` 的来源，构建配方 | AGPL-3.0 |

`server/` 直接派生自 ywz626 的实现；`client/recipe/` 直接派生自 hirofumo 的配方。
两者都是**第三方项目，不是 Readest 官方**，也与本仓库的维护者无隶属关系。

本仓库同样以 **AGPL-3.0** 发布，见 [`server/LICENSE`](server/LICENSE)。

## 组成

| 目录 | 内容 |
|---|---|
| [`server/`](server/) | Go 同步服务端。单二进制，SQLite 或 PostgreSQL，本地磁盘或 S3。部署见 [server/README.md](server/README.md) |
| [`client/recipe/`](client/recipe/) | 客户端构建补丁。构建见 [client/recipe/README.md](client/recipe/README.md) |
| [`web/`](web/) | Web 版预留位置 |

## 发布配置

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

## 许可

AGPL-3.0，见 [`server/LICENSE`](server/LICENSE)。
