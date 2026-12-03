# 自托管登录排查记录

按时间顺序记下三类问题：症状、根因、以及**当时为什么会判断错**。最后一部分是本项目
特有的坑，新接手的人最可能再踩一遍。

适用范围：`server/` 的 OIDC 登录、`client/recipe/` 的构建补丁、两者之间的接口契约。

---

## 一、客户端要求两个 token，服务端只给了一个

**症状**：浏览器里 Typecho 授权流程走完了（服务端日志有 callback 的 302），客户端仍
停在未登录，页面只闪一下空白。

**根因** 在 `apps/readest-app/src/helpers/auth.ts`：

```ts
if (!accessToken || !refreshToken) {          // 两个都必须有
  const { data } = await supabase.auth.getSession();
  ...
  navigate('/library');
  return;
}
const { error } = await supabase.auth.setSession({ access_token, refresh_token });
```

服务端只签发了 access token，于是走进第一个分支。自建服务端没有 supabase-js 能恢复
的会话，`getSession()` 返回空，最终落到 `/auth/error`。

**修法**：OIDC 回调同时签发 refresh token。服务端本来就有完整实现
（`auth.Service.IssueRefreshToken`，GoTrue 兼容层在用），只是 OIDC 路径没调用它。

**当时为什么判断错**：只看服务端日志。日志显示 callback 返回 302，就认为链路通了。
但 302 只证明 token 发出去了，**不证明客户端会接受**——真正的约束在客户端源码里。

---

## 二、四个固定按钮在自托管实例上全部 404

**症状**：登录页有 Google / Apple / GitHub / Discord 四个按钮，点任何一个都是 404。

**根因**：客户端渲染的按钮列表写死在上游代码里，部署改不了。它调用的是
`<supabaseUrl>/auth/v1/authorize?provider=X`，而自托管实例通常一个 provider 都没配，
直通转发就 404。

**修法**：`/auth/v1/authorize` 对**未配置**的 provider 降级到已配置的通用 OIDC。
点「使用 Google 登录」会到运营者自己的身份提供方；真正配置了的 provider 保留原流程。

**备选方案被否决的原因**：曾实现过「客户端向 `/api/auth/config` 拉 channels 再渲染
按钮」，已回退。原因是它改动了 `AuthPanel.tsx`——上游文件，每次跟进 upstream 都要重新
验证；而服务端降级不需要客户端改动，回归面小得多。

---

## 三、安卓显示「链接已过期」

**症状**：安卓上首次登录正常，或显示 `This sign-in link has expired. Please try again.`

**根因**：nginx 日志里同一个 state 在同一秒被请求两次：

```
16:54:19  302  UA=EdgA/157  ← 首次，token 已签发
16:54:19  400  UA=EdgA/157  ← 重试，state 已消费
```

安卓浏览器拿到 302（`Location: readest://auth-callback`）后无法加载自定义协议，会把
回调 URL 再请求一次。第二次必然失败，而用户看到的是第二个响应的页面。

**修法**：完成 flow 时把答案记进 `StateStore.results`，保留 2 分钟；`Consume` 失败时
先 `Recall`，命中就用同一份答案再跳一次。

**state 仍然单次使用**——测试断言了二次 `Consume` 依旧失败。重放走独立的结果缓存，
只影响「同一个 state 刚完成」这一种情况。

**为什么没按 UA 判断**：两次请求的 UA 完全相同。按 UA 分支救不了——问题不在识别客户端，
在于浏览器加载不了自定义协议，而服务端手上没有第二个可用地址（客户端传来的
`redirect_to` 本身就是 `readest://`）。

**这不是根治**：如果浏览器重试超过 2 分钟或重试多次，仍会失败。根治方向是让安卓改用
本地回环（`USE_CUSTOM_OAUTH` + 客户端起 localhost 服务），那需要重发 APK。

---

## 四、这个项目特有的坑

### 1. 前端二进制里搜不到字符串是正常的

`readest-portable.exe` 的前端资源经过 zstd 压缩。搜 `fetchSignInChannels` 搜不到，
**不代表补丁没进去**。对照实验：连界面标题 `Sign in to Readest` 也搜不到。

判断补丁是否生效，看构建日志：

```
[unlock] signInChannels.ts: added
[unlock] AuthPanel.tsx: sign-in channels wired
```

### 2. localStorage 用 LevelDB 分段存储，直接搜 key 会漏

`readest.serverUrl` 这类 key 在 `.ldb` 文件里是碎片化的，`grep` 找不到不等于不存在。
可靠的办法是把二进制过滤掉再按文本找，或者干脆在应用里读。

### 3. Tauri 签名密钥有两处极易写错

| 项 | 正确 | 错误后果 |
|---|---|---|
| 布局 | 158 字节，`Ed`/`Sc`/`B2` + salt + ops + mem + keynum + sk + 校验和 | 长度不对直接解码失败 |
| 加密 | 104 字节 scrypt 流的 **XOR** | 按 secretbox 写会得到「能生成、能自测通过、CI 报 Wrong password」的密钥 |
| scrypt 参数 | `raw_scrypt_params` 换算后 `N = 2^15`，**不是** `opslimit` | 同上 |
| 填进 GitHub 的值 | **整个 `.key` 文件的 base64** | 填文件里第二行 → `invalid utf-8 sequence` |

用 `server/gensignkey.go` 生成、`server/checkkey.go` 校验。**只信 `checksum verified`**：
自己写的验证器如果沿用了错误的假设，会一路通过到 CI 才报错。

### 4. GHCR 包独立于仓库存在

删掉仓库不会删掉它的包，包还带着自己的权限列表。新仓库的 `GITHUB_TOKEN` 不在其中，
即使工作流有 `packages: write` 也会被拒：

```
denied: permission_denied: write_package
```

要么去旧包设置里授权，要么换个包名——本项目选了后者。

### 5. `gh api` 的 `-f` 与 `-F`

`-f force=true` 发的是字符串 `"true"`，需要布尔的端点会拒绝。用 `-F`（类型化）。

排查时还被 `> /dev/null` 坑过：失败时 `gh` 的错误被丢弃，日志里只剩脚本自身的回显，
看不到拒绝原因。

---

## 五、验证清单

改完登录相关代码后，至少跑：

```bash
cd server
go build -buildvcs=false ./...
go vet ./...
go test ./... -count=1
```

手工验证降级是否生效（不依赖客户端）：

```bash
for p in google apple github discord; do
  curl -sk -o /dev/null -D - \
    "https://<host>/auth/v1/authorize?provider=$p" \
    | grep -i '^location:'
done
# 四个都应指向 /api/auth/oauth/oidc/start
```

确认回调确实带上了两个 token：看服务端日志里 `callback` 那次 302 的
`Location`，应含 `access_token=` 与 `refresh_token=`。
