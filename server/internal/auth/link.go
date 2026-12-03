package auth

import (
	"html/template"
	"net/http"
	"strings"
)

// The /link approval page.
//
// Device code sign-in has two halves: the client shows a code, and a device that
// is already signed in approves it. The client's `verification_uri` points here,
// so this page is the second half.
//
// It authenticates with the account password rather than reusing a blog session:
// this page is served from the sync server's origin, the blog runs on another
// origin, and its cookie is not visible here. Asking for the password is the
// honest version of that — the alternative is a cross-origin cookie dance that
// buys nothing, because whoever approves already knows the password.
//
// The page is deliberately a single self-contained document: it is opened on a
// phone straight from a QR code, often on a slow connection, and a page that
// needs three assets to render is a page that half-renders.

// linkPageTemplate renders the approval form.
//
// The code arrives either pre-filled (`?code=ABCD-EFGH`, from
// verification_uri_complete) or typed by hand.
var linkPageTemplate = template.Must(template.New("link").Parse(`<!doctype html>
<html lang="zh">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>批准登录 — Readest</title>
<style>
  :root { color-scheme: light dark; }
  body {
    font: 16px/1.6 system-ui, -apple-system, "Segoe UI", sans-serif;
    max-width: 26rem; margin: 10vh auto; padding: 0 1.5rem;
  }
  h1 { font-size: 1.25rem; margin: 0 0 .4rem; }
  p.lead { color: #666; margin: 0 0 1.6rem; font-size: .95rem; }
  label { display: block; font-size: .875rem; margin: 1rem 0 .35rem; color: #444; }
  input {
    width: 100%; box-sizing: border-box; padding: .6rem .7rem;
    font-size: 1rem; border: 1px solid #ccc; border-radius: .4rem;
    background: transparent; color: inherit;
  }
  input:focus { outline: 2px solid #0d9488; outline-offset: 1px; }
  #user_code { text-transform: uppercase; letter-spacing: .08em; font-family: ui-monospace, monospace; }
  button {
    width: 100%; margin-top: 1.4rem; padding: .7rem 1rem;
    font-size: 1rem; font-weight: 600; border: 0; border-radius: .4rem;
    background: #0d9488; color: #fff; cursor: pointer;
  }
  button:disabled { opacity: .55; cursor: default; }
  .msg { margin-top: 1.1rem; padding: .7rem .8rem; border-radius: .4rem; font-size: .9rem; display: none; }
  .msg.err { display: block; background: #fee2e2; color: #991b1b; }
  .msg.ok  { display: block; background: #d1fae5; color: #065f46; }
  .hint { margin-top: 2rem; font-size: .8rem; color: #888; }
</style>
</head>
<body>
  <h1>批准登录</h1>
  <p class="lead">确认下面的代码后，正在等待的那台设备就能登录你的 Readest 账户。</p>

  <form id="f" autocomplete="on">
    <label for="user_code">设备上显示的代码</label>
    <input id="user_code" name="user_code" value="{{.Code}}" placeholder="XXXX-XXXX"
           autocapitalize="characters" autocorrect="off" spellcheck="false" required>

    <label for="email">账户邮箱</label>
    <input id="email" name="email" type="email" placeholder="you@example.com" required>

    <label for="password">密码</label>
    <input id="password" name="password" type="password" placeholder="账户密码" required>

    <button id="go" type="submit">批准</button>
  </form>

  <div id="msg" class="msg"></div>
  <p class="hint">代码只在一台设备上一次有效，十分钟后过期。</p>

<script>
(function () {
  var form = document.getElementById('f');
  var btn = document.getElementById('go');
  var msg = document.getElementById('msg');
  var codeInput = document.getElementById('user_code');

  // 允许输入小写、空格或无横线，服务端会归一化。
  codeInput.addEventListener('input', function () {
    this.value = this.value.toUpperCase();
  });

  function show(kind, text) {
    msg.className = 'msg ' + kind;
    msg.textContent = text;
  }

  form.addEventListener('submit', async function (e) {
    e.preventDefault();
    btn.disabled = true;
    show('', '');

    var code = codeInput.value.trim();
    var email = document.getElementById('email').value.trim();
    var password = document.getElementById('password').value;

    try {
      // 1) 用账户密码换一个 token。密码只发给本服务，不离开这一跳。
      var loginResp = await fetch('/api/auth', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ email: email, password: password })
      });
      var login = await loginResp.json().catch(function () { return {}; });
      if (!loginResp.ok || !login.access_token) {
        show('err', login.error || '邮箱或密码不正确。');
        btn.disabled = false;
        return;
      }

      // 2) 用它批准这串代码。
      var approveResp = await fetch('/api/auth/device/approve', {
        method: 'POST',
        headers: {
          'Content-Type': 'application/json',
          'Authorization': 'Bearer ' + login.access_token
        },
        body: JSON.stringify({ user_code: code })
      });
      var approve = await approveResp.json().catch(function () { return {}; });
      if (!approveResp.ok) {
        show('err', approve.error || '无法批准该代码。');
        btn.disabled = false;
        return;
      }

      // 成功后清空密码，避免它留在页面里。
      document.getElementById('password').value = '';
      form.querySelector('button').disabled = true;
      show('ok', '已批准。可以回到那台设备继续了。');
    } catch (err) {
      show('err', '网络错误，请重试。');
      btn.disabled = false;
    }
  });
})();
</script>
</body>
</html>
`))

// LinkPage serves GET /link: the device-code approval page.
func (h *Handler) LinkPage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if h.devices == nil {
		writePageError(w, http.StatusServiceUnavailable,
			"设备登录不可用", "这台服务器没有启用设备码登录。")
		return
	}
	// verification_uri_complete pre-fills the code so a phone landing here from a
	// QR code only has to enter the password.
	code := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("code")))

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	// The page posts nothing cross-origin, so it can be locked down. Inline script
	// and style are allowed because the page is one document by design.
	w.Header().Set("Content-Security-Policy",
		"default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; "+
			"connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")

	if err := linkPageTemplate.Execute(w, struct{ Code string }{Code: code}); err != nil {
		// Headers are already written; log-worthy but nothing else to do.
		return
	}
}

// writePageError writes a plain error page for the browser-facing /link route.
func writePageError(w http.ResponseWriter, status int, title, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	page := "<!doctype html><html lang=\"zh\"><meta charset=\"utf-8\">" +
		"<meta name=\"viewport\" content=\"width=device-width,initial-scale=1\">" +
		"<title>" + template.HTMLEscapeString(title) + "</title>" +
		"<body style=\"font:16px/1.6 system-ui,sans-serif;max-width:30rem;margin:15vh auto;padding:0 1.5rem\">" +
		"<h1 style=\"font-size:1.2rem\">" + template.HTMLEscapeString(title) + "</h1>" +
		"<p style=\"color:#666\">" + template.HTMLEscapeString(body) + "</p></body></html>"
	_, _ = w.Write([]byte(page))
}
