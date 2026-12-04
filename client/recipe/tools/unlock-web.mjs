#!/usr/bin/env node
/**
 * unlock-web.mjs — 为 Web 版 Readest 打补丁
 *
 * 与 unlock.mjs 分开，而不是给它加 --platform 开关：桌面版那套补丁已经验证过，
 * 混进平台分支会让回归面变大；而 Web 版并不需要其中五个 Tauri/iOS/Android
 * 专属的函数（tauri.conf.json、AboutWindow、updater keys、PageFlipModel、
 * OnDeviceLLM）。这里只保留对 Web 成立的五个：
 *
 *   patchAccessModule      付费闸门交由自托管服务器决定
 *   patchAppConstants      更新检查指向本项目的 manifest
 *   patchCosmeticUi        去掉升级徽标
 *   patchServerUrlSetting  Settings 里的「自托管」入口
 *   patchTranslations      对应文案
 *
 * 用法：
 *   node tools/unlock-web.mjs --root /path/to/readest
 *
 * 环境变量：
 *   READEST_UNLOCKED_REPO  覆盖仓库 slug（默认取 GITHUB_REPOSITORY）
 *   READEST_ROOT           等同 --root
 */

import { appendFileSync, existsSync, readFileSync, writeFileSync } from 'node:fs';
import path from 'node:path';

/* ------------------------------------------------------------------ 常量 */

const MARKER = '[readest-unlocked]';

/**
 * Where this build takes its updates from. The in-app updater is redirected
 * here so a shipped build can never be offered — and silently re-locked by — an
 * official release. Override with READEST_UNLOCKED_REPO if the repo moves.
 */

const REPO =
  process.env['READEST_UNLOCKED_REPO'] ??
  process.env['GITHUB_REPOSITORY'] ??
  'my-world-only-me/Readest-Unofficial';

const REPO_URL = `https://github.com/${REPO}`;
/**
 * What the About dialog calls this project: the repository's own name, not the
 * `owner/name` slug, so the label still matches if READEST_UNLOCKED_REPO moves.
 */

const REPO_NAME = REPO.split('/').pop() ?? REPO;

const RELEASES_URL = `${REPO_URL}/releases/latest`;

const RELEASE_DOWNLOAD_BASE = `${REPO_URL}/releases/latest/download`;

const UPDATER_MANIFEST_URL = `${RELEASE_DOWNLOAD_BASE}/latest.json`;
// The nightly channel is the rolling Nightly Build pre-release, not the numbered
// release: a fixed tag, so its manifest lives under that release's assets.

const NIGHTLY_DOWNLOAD_BASE = `${REPO_URL}/releases/download/NightlyBuild`;

const NIGHTLY_MANIFEST_URL = `${NIGHTLY_DOWNLOAD_BASE}/nightly.json`;

/**
 * Public half of the key in this repository's TAURI_SIGNING_PRIVATE_KEY.
 *
 * Overridable on purpose. Tauri's updater takes a single `pubkey` (see
 * plugins/updater/src/config.rs — `pub: String`), so rotating the signing key
 * means shipping one release that is signed with the *old* key and carries the
 * *new* public key. Being able to do that by setting a variable, instead of
 * editing and re-verifying this file under time pressure, is the difference
 * between a rotation that works and one that gets rushed.
 *
 * `verify.mjs` reads the same variable; set it wherever either one runs.
 */

const UPDATER_PUBKEY =
  // `||` and not `??`: an unset GitHub variable arrives as an empty string, and
  // an empty pubkey would silently produce a build that can never verify an
  // update. Same trap `isSelfHosted()` documents upstream.
  process.env['READEST_UNLOCKED_UPDATER_PUBKEY'] ||
  'dW50cnVzdGVkIGNvbW1lbnQ6IG1pbmlzaWduIHB1YmxpYyBrZXk6IDg3RDUzQjUzOTgwNUM0NjgKUldSb3hBV1lVenZWaDM2Tk02R2hGY3U1M1VzRFl6WlZrTnUxYTJmT3FxbGF3bndzTG9RWlA5UmEK';

/* ------------------------------------------------------------------ helpers */

const SENTINEL_GATE = `// ${MARKER} Premium gates open only while a self-hosted server is connected.`;

const SENTINEL_MARKER = `// ${MARKER} Build marker: identifiable from the shipped bundle.`;

const SENTINEL_NOTICE = `{/* ${MARKER} modification notice (AGPL section 5) */}`;

const GATE_ANCHOR = `export const isCustomizationAllowed = (plan: UserPlan, customizationPurchased: boolean): boolean =>
  isSelfHosted() || customizationPurchased || PREMIUM_PLANS.includes(plan);`;

const GATE_REPLACEMENT = `export const isCustomizationAllowed = (plan: UserPlan, customizationPurchased: boolean): boolean => {
  ${SENTINEL_GATE}
  // A connected self-hosted server takes over: it issues the plan claim, so the
  // client stops second-guessing it. getRuntimeConfig() returns the operator's
  // origin only while such a server is configured AND enabled, and undefined
  // otherwise — so with no server the original conditions below decide, exactly
  // as upstream. (access.ts already imports getRuntimeConfig for supabaseUrl.)
  const custom = getRuntimeConfig();
  if (custom?.apiBaseUrl) return true;
  return isSelfHosted() || customizationPurchased || PREMIUM_PLANS.includes(plan);
};`;

const BUILD_MARKER_BLOCK = `
${SENTINEL_MARKER}
if (typeof globalThis !== 'undefined') {
  (globalThis as unknown as { __READEST_UNLOCKED__?: boolean }).__READEST_UNLOCKED__ = true;
}
`;

const SENTINEL_CONSTANTS = `// ${MARKER} Update endpoints and signing key are this project's.`;

const ABOUT_LINK_LABELS = [
  {
    label: 'AboutWindow.tsx/upstream link label',
    from: `<Link href='https://github.com/readest/readest' className='text-blue-500 underline'>\n                github.com/readest/readest\n              </Link>`,
    to: `<Link href='https://github.com/readest/readest' className='text-blue-500 underline'>\n                readest\n              </Link>`,
  },
  {
    label: 'AboutWindow.tsx/project link label',
    from: `<Link href='${REPO_URL}' className='text-blue-500 underline'>\n                ${REPO}\n              </Link>`,
    // Split across lines like the licence link above it: the one-line form broke
    // the formatter's 100 columns once the label stopped being the URL.
    to: `<Link\n                href='${REPO_URL}'\n                className='text-blue-500 underline'\n              >\n                ${REPO_NAME}\n              </Link>`,
  },
];

/**
 * AGPL section 5 wants a modified version to carry a prominent notice, and the
 * About dialog is the one place a user actually reads.
 */

const SERVER_URL_KEY = 'readest.serverUrl';

const SERVER_ANON_KEY = 'readest.supabaseAnonKey';
/**
 * Whether the stored server is the one the app talks to. Disconnecting clears this
 * switch and keeps the URL, so reconnecting is one click — the behaviour the WebDAV
 * panel has, where its credentials survive a disconnect.
 */

const SERVER_ENABLED_KEY = 'readest.serverEnabled';

const RUNTIME_CONFIG_TYPE_ANCHOR = `  apiBaseUrl?: string;`;

/**
 * getRuntimeConfig has two shapes in the wild, because the two channels build
 * from different upstream refs: a release tag still carries the single
 * expression, while main falls back to the config the previous page load saved
 * (a cached load can run a chunk before /runtime-config.js).
 *
 * One recipe serves both, so it accepts either shape and keeps whichever body
 * upstream wrote — `base` below — underneath the stored server override.
 */

const RUNTIME_CONFIG_VARIANTS = [
  {
    // upstream main, after the cached-load fix
    anchor: `export const getRuntimeConfig = () =>
  typeof window === 'undefined'
    ? undefined
    : (window.__READEST_RUNTIME_CONFIG ?? getSavedRuntimeConfig());`,
    base: 'window.__READEST_RUNTIME_CONFIG ?? getSavedRuntimeConfig()',
  },
  {
    // release tags before that fix
    anchor: `export const getRuntimeConfig = () =>
  typeof window === 'undefined' ? undefined : window.__READEST_RUNTIME_CONFIG;`,
    base: 'window.__READEST_RUNTIME_CONFIG',
  },
];

const SENTINEL_SELF_HOSTED = `{/* ${MARKER} self-hosted sub-page, reached from the Custom list like Integrations → WebDAV */}`;

const PANEL_STATE_SENTINEL = `  // ${MARKER} self-hosted server override`;

/** Upstream's react import, which gains the WebDAV panel's eye icons. */

const PANEL_ICONS_ANCHOR = `import React, { useEffect, useRef, useState } from 'react';`;

const PANEL_ICONS = `import React, { useEffect, useRef, useState } from 'react';
import { MdVisibility, MdVisibilityOff } from 'react-icons/md';`;

/** Upstream's import line, which the panel's new row and page extend. */

const PANEL_IMPORT_ANCHOR = `import { BoxedList } from './primitives';`;

const PANEL_IMPORTS = `import { BoxedList, NavigationRow, SectionTitle, Tips } from './primitives';
import SubPageHeader from './SubPageHeader';
import { useKeyDownActions } from '@/hooks/useKeyDownActions';
import { eventDispatcher } from '@/utils/event';
import { fetchWithTimeout } from '@/utils/fetch';
import { isCustomServerEnabled } from '@/services/runtimeConfig';`;

/**
 * The server state, written whole. The two long initialisers are wrapped the way
 * the formatter wants them (100 columns), so a patched tree survives `pnpm format`
 * untouched.
 */

const PANEL_STATE_BLOCK = `  // ${MARKER} self-hosted server override. The address these fields write is read
  // by services/runtimeConfig.ts, and so is the switch that says whether the app
  // is pointed at it.
  const [draftServerUrl, setDraftServerUrl] = useState<string>(() =>
    typeof window === 'undefined' ? '' : (window.localStorage?.getItem('${SERVER_URL_KEY}') ?? ''),
  );
  const [draftAnonKey, setDraftAnonKey] = useState<string>(() =>
    typeof window === 'undefined'
      ? ''
      : (window.localStorage?.getItem('${SERVER_ANON_KEY}') ?? ''),
  );
  // The anon key is a secret: masked by default, with the WebDAV panel's eye toggle.
  const [showAnonKey, setShowAnonKey] = useState(false);
  const [showSelfHosted, setShowSelfHosted] = useState(false);
  const [isConnecting, setIsConnecting] = useState(false);
  /** Whether the stored server is the active one — the switch Disconnect clears. */
  const [isServerConfigured, setIsServerConfigured] = useState<boolean>(
    () => isCustomServerEnabled() && !!draftServerUrl,
  );
  const storeServerSettings = (url: string, anonKey: string, enabled: boolean) => {
    const store = (key: string, value: string) => {
      if (value) window.localStorage.setItem(key, value);
      else window.localStorage.removeItem(key);
    };
    store('${SERVER_URL_KEY}', url);
    store('${SERVER_ANON_KEY}', anonKey);
    // An explicit 'false' keeps the address but stops the app from using it.
    store('${SERVER_ENABLED_KEY}', enabled ? 'true' : 'false');
  };
  // Connect probes the origin once, the way the WebDAV panel probes its server:
  // the app's own fetch helper, so the answer matches what the app itself will
  // experience, and the same user-facing strings. Any answer means the host is
  // there — only a dead host or a 5xx refuses the connect, because a stricter
  // status check would reject working setups that sit behind a reverse proxy.
  const checkServerReachable = async (url: string): Promise<string | null> => {
    let target: URL;
    try {
      // A bare host:port is not a URL at all: it would be resolved relative to the
      // app's own origin and probe that instead. Anything that is not http(s) is
      // rejected before a request is made.
      target = new URL(\`\${url}/\`);
    } catch {
      return _('Please enter a valid http(s) URL');
    }
    if (target.protocol !== 'http:' && target.protocol !== 'https:') {
      return _('Please enter a valid http(s) URL');
    }
    try {
      const response = await fetchWithTimeout(target.toString(), { method: 'GET' });
      if (response.status >= 500) {
        return _('Unexpected server response (status {{status}})', { status: response.status });
      }
      return null;
    } catch (error) {
      return \`\${_('Network error')}: \${error instanceof Error ? error.message : String(error)}\`;
    }
  };
  // Both the API base and the Supabase client are resolved once, at startup, so a
  // change only takes effect after a reload — and the toast has to paint first.
  const restartWithNotice = (message: string) => {
    eventDispatcher.dispatch('toast', { type: 'info', message });
    window.setTimeout(() => window.location.reload(), 1200);
  };
  const handleConnect = async () => {
    const url = draftServerUrl.trim().replace(/\\/+$/, '');
    if (!url) return;
    setIsConnecting(true);
    const problem = await checkServerReachable(url);
    setIsConnecting(false);
    if (problem) {
      eventDispatcher.dispatch('toast', {
        type: 'error',
        message: \`\${_('Failed to connect')}: \${problem}\`,
      });
      return;
    }
    setDraftServerUrl(url);
    setIsServerConfigured(true);
    storeServerSettings(url, draftAnonKey.trim(), true);
    restartWithNotice(_('Connected'));
  };
  const handleDisconnect = () => {
    // Keep the address so a reconnect is one click, the way the WebDAV panel keeps
    // its credentials; only the switch goes off, and the app falls back to the
    // official servers on the reload.
    setIsServerConfigured(false);
    storeServerSettings(draftServerUrl, draftAnonKey, false);
    restartWithNotice(_('Disconnected'));
  };
  // Android Back / Esc steps out of the sub-page instead of closing Settings, the
  // way the Integrations sub-pages behave.
  useKeyDownActions({ enabled: showSelfHosted, onCancel: () => setShowSelfHosted(false) });
`;

/** The component's main `return`, which the sub-page is emitted above. */

const PANEL_RETURN_ANCHOR = `  return (
    <div
      className={clsx(
        'my-4 w-full space-y-6',`;

/** The list row that pushes into the sub-page, with its connection status. */

const PANEL_ROW = `      <BoxedList data-setting-id='settings.custom.selfHosted'>
        <NavigationRow
          title={_('Self-hosted')}
          status={isServerConfigured ? _('Connected') : _('Not connected')}
          onClick={() => setShowSelfHosted(true)}
        />
      </BoxedList>
`;

const PANEL_SUB_PAGE = `  if (showSelfHosted) {
    return (
      <div className='my-4 w-full'>
        ${SENTINEL_SELF_HOSTED}
        <SubPageHeader
          parentLabel={_('Custom')}
          currentLabel={_('Self-hosted')}
          description={_('Connect the app to your own Readest server')}
          onBack={() => setShowSelfHosted(false)}
        />
        {isServerConfigured ? (
          <div className='space-y-5'>
            <p className='text-base-content/70 px-4 text-sm leading-relaxed break-all'>
              {_('Connected to {{url}}', { url: draftServerUrl })}
            </p>
            <div className='flex justify-end'>
              <button
                type='button'
                onClick={handleDisconnect}
                className={clsx(
                  'eink-bordered',
                  'h-10 rounded-lg px-4 text-sm font-medium',
                  'text-error hover:bg-error/10',
                  'transition-colors duration-150',
                  'focus-visible:ring-error/40 focus-visible:outline-hidden focus-visible:ring-2',
                )}
              >
                {_('Disconnect')}
              </button>
            </div>
          </div>
        ) : (
          <form
            className='space-y-4'
            onSubmit={(event) => {
              event.preventDefault();
              void handleConnect();
            }}
          >
            <div className='space-y-1.5'>
              <SectionTitle as='label' htmlFor='selfHostedServerUrl' className='block'>
                {_('Server URL')}
              </SectionTitle>
              <input
                id='selfHostedServerUrl'
                className='input eink-bordered h-11 w-full text-sm focus:outline-hidden'
                type='text'
                inputMode='url'
                spellCheck='false'
                autoCapitalize='off'
                autoCorrect='off'
                placeholder='https://readest.com'
                value={draftServerUrl}
                onChange={(event) => setDraftServerUrl(event.target.value)}
              />
            </div>

            <div className='space-y-1.5'>
              <SectionTitle as='label' htmlFor='selfHostedAnonKey' className='block'>
                {_('Supabase anon key (optional)')}
              </SectionTitle>
              <div className='relative'>
                <input
                  id='selfHostedAnonKey'
                  className='input eink-bordered h-11 w-full pe-11 text-sm focus:outline-hidden'
                  type={showAnonKey ? 'text' : 'password'}
                  spellCheck='false'
                  autoCapitalize='off'
                  autoCorrect='off'
                  autoComplete='off'
                  value={draftAnonKey}
                  onChange={(event) => setDraftAnonKey(event.target.value)}
                />
                <button
                  type='button'
                  onClick={() => setShowAnonKey((v) => !v)}
                  className={clsx(
                    'absolute end-2 top-1/2 -translate-y-1/2',
                    'flex h-8 w-8 items-center justify-center rounded-sm',
                    'text-base-content/60 hover:text-base-content',
                    'hover:bg-base-200/60 transition-colors duration-150',
                    'focus-visible:ring-base-content/15 focus-visible:outline-hidden focus-visible:ring-2',
                  )}
                  aria-label={showAnonKey ? _('Hide password') : _('Show password')}
                  title={showAnonKey ? _('Hide password') : _('Show password')}
                  tabIndex={-1}
                >
                  {showAnonKey ? (
                    <MdVisibilityOff className='h-4 w-4' />
                  ) : (
                    <MdVisibility className='h-4 w-4' />
                  )}
                </button>
              </div>
            </div>

            <div className='flex justify-end pt-1'>
              <button
                type='submit'
                disabled={isConnecting || !draftServerUrl}
                className={clsx(
                  'btn btn-contrast',
                  'h-10 min-h-10 rounded-lg border-0 px-5 text-sm font-medium',
                  'focus-visible:ring-base-content/40 focus-visible:outline-hidden focus-visible:ring-2',
                  isConnecting && 'opacity-60',
                )}
              >
                {isConnecting ? (
                  <span className='loading loading-spinner loading-sm' />
                ) : (
                  _('Connect')
                )}
              </button>
            </div>
          </form>
        )}

        <div className='mt-5'>
          <Tips>
            <li>
              {_(
                'Point the app at your own Readest server. Disconnecting returns to the official servers.',
              )}
            </li>
          </Tips>
        </div>
      </div>
    );
  }

`;

// Sentinels mark work this script has already done, so a re-run is a no-op.
const SENTINEL_TELEMETRY = '// [readest-unlocked] self-hosted: no telemetry';
const SENTINEL_COVER_URL = '// [readest-unlocked] cover url from the server';
const SENTINEL_COVER_MISSING = '// [readest-unlocked] no cover, no request';
const SENTINEL_COVER = '// [readest-unlocked] remote cover fallback';

const SERVER_TRANSLATIONS = {
  'zh-CN': {
    'Self-hosted': '自托管',
    'Connect the app to your own Readest server': '把应用连接到自建的 Readest 服务器',
    'Connected to {{url}}': '已连接到 {{url}}',
    'Supabase anon key (optional)': 'Supabase 匿名密钥（可选）',
    'Point the app at your own Readest server. Disconnecting returns to the official servers.':
      '把应用指向你自己的 Readest 服务器。断开连接即可回到官方服务器。',
  },
  'zh-TW': {
    'Self-hosted': '自架',
    'Connect the app to your own Readest server': '把應用連接到自架的 Readest 伺服器',
    'Connected to {{url}}': '已連線到 {{url}}',
    'Supabase anon key (optional)': 'Supabase 匿名金鑰（選填）',
    'Point the app at your own Readest server. Disconnecting returns to the official servers.':
      '把應用指向你自己的 Readest 伺服器。斷開連接即可回到官方伺服器。',
  },
};

const COSMETIC_PATCHES = [
  {
    label: 'library settings upgrade entry',
    file: ['apps', 'readest-app', 'src', 'app', 'library', 'components', 'SettingsMenu.tsx'],
    sentinel: `{/* ${MARKER} upgrade entry hidden in this build */}`,
    anchor: `      {user && userProfilePlan === 'free' && (
        <MenuItem label={_('Upgrade to Readest Premium')} onClick={handleUpgrade} />
      )}`,
    replacement: `      {/* ${MARKER} upgrade entry hidden in this build */}
      {false && user && userProfilePlan === 'free' && (
        <MenuItem label={_('Upgrade to Readest Premium')} onClick={handleUpgrade} />
      )}`,
  },
  {
    label: 'read-aloud offline-audio premium chip',
    file: [
      'apps',
      'readest-app',
      'src',
      'app',
      'reader',
      'components',
      'tts',
      'TTSPlayerSheet.tsx',
    ],
    sentinel: `${MARKER} entitled builds never chip this row`,
    anchor: `  const premiumBadge =
    !user || (userProfilePlan !== undefined && !isDownloadPremium) ? _('Premium') : undefined;`,
    replacement: `  // ${MARKER} entitled builds never chip this row, signed in or not
  const premiumBadge =
    !isDownloadPremium && (!user || (userProfilePlan !== undefined && !isDownloadPremium))
      ? _('Premium')
      : undefined;`,
  },
];

const ENV_VARS = {
  NEXT_PUBLIC_APP_PLATFORM: 'tauri',
  NEXT_PUBLIC_SELF_HOSTED: 'true',
  SELF_HOSTED: 'true',
  NEXT_PUBLIC_STORAGE_FIXED_QUOTA: '53687091200',
  NEXT_PUBLIC_TRANSLATION_FIXED_QUOTA: '500000',
};

/** Merge KEY=value pairs into a dotenv file without disturbing other lines. */

/* ------------------------------------------------------------- 小工具 */

function fail(message) {
  console.error(`\n[unlock] ERROR: ${message}\n`);
  process.exit(1);
}

function log(message) {
  console.log(`[unlock] ${message}`);
}

function warn(message) {
  console.warn(`[unlock] WARNING: ${message}`);
}

/** Read a file as LF text, remembering the original EOL style. */

function readText(file) {
  if (!existsSync(file)) fail(`expected file is missing: ${file}`);
  const raw = readFileSync(file, 'utf8');
  const eol = raw.includes('\r\n') ? '\r\n' : '\n';
  return { text: raw.replace(/\r\n/g, '\n'), eol };
}

function writeText(file, text, eol) {
  writeFileSync(file, eol === '\n' ? text : text.replace(/\n/g, eol), 'utf8');
}

/**
 * Replace `anchor` with `replacement`. Refuses to continue when the anchor is
 * absent, because that means upstream moved the code we depend on.
 */

function replaceOnce(text, anchor, replacement, label) {
  const occurrences = text.split(anchor).length - 1;
  if (occurrences === 0) {
    fail(
      `${label}: anchor not found. Upstream changed this code; update tools/unlock.mjs.\n` +
        `  --- expected anchor ---\n${anchor}\n  -----------------------`,
    );
  }
  if (occurrences > 1) {
    fail(`${label}: anchor is ambiguous (${occurrences} matches); update tools/unlock.mjs.`);
  }
  return text.replace(anchor, replacement);
}

/* ------------------------------------------------------------ patch 1 + 2 */

function mergeEnvFile(file, vars) {
  const eol = existsSync(file) && readFileSync(file, 'utf8').includes('\r\n') ? '\r\n' : '\n';
  const existing = existsSync(file) ? readFileSync(file, 'utf8').replace(/\r\n/g, '\n') : '';
  const lines = existing.length ? existing.replace(/\n$/, '').split('\n') : [];
  const seen = new Set();
  let changed = !existing.length;

  const next = lines.map((line) => {
    const match = line.match(/^\s*([A-Za-z0-9_]+)\s*=/);
    if (!match || !(match[1] in vars)) return line;
    seen.add(match[1]);
    const desired = `${match[1]}=${vars[match[1]]}`;
    if (line !== desired) changed = true;
    return desired;
  });

  for (const [key, value] of Object.entries(vars)) {
    if (seen.has(key)) continue;
    next.push(`${key}=${value}`);
    changed = true;
  }

  if (!changed) return false;
  writeFileSync(file, `${next.join(eol)}${eol}`, 'utf8');
  return true;
}

const parseRoot = () => {
  const i = process.argv.indexOf('--root');
  if (i !== -1) {
    const value = process.argv[i + 1];
    if (!value) fail('--root requires a path');
    return path.resolve(value);
  }
  return path.resolve(process.env['READEST_ROOT'] ?? process.cwd());
};

const runtimeConfigReplacement = (base) => `// ${MARKER} keys shared with the Settings entry in MiscPanel.
export const CUSTOM_SERVER_URL_KEY = '${SERVER_URL_KEY}';
export const CUSTOM_SERVER_ANON_KEY = '${SERVER_ANON_KEY}';
export const CUSTOM_SERVER_ENABLED_KEY = '${SERVER_ENABLED_KEY}';

const readStoredSetting = (key: string): string | null => {
  if (typeof window === 'undefined') return null;
  try {
    return window.localStorage?.getItem(key) || null;
  } catch {
    // A webview with storage disabled must not break startup.
    return null;
  }
};

/**
 * Normalise a self-hosted address to the shape the rest of the app assumes:
 * an http(s) scheme and exactly one trailing slash.
 *
 * Without the slash a relative join lands on the wrong host — "https://host"
 * plus "api/..." becomes "https://hostapi/...", which never resolves, so the
 * request dies before it leaves the app and surfaces as "Failed to fetch".
 * The connect probe normalised by hand (new URL(url + "/")) which is why the
 * probe passed while every call after it failed.
 *
 * A value that is not a parseable http(s) URL comes back trimmed but otherwise
 * untouched, so a typo still reaches the panel's own validation.
 */
export const normalizeServerUrl = (raw: string): string => {
  const trimmed = raw.trim();
  if (!trimmed) return '';
  try {
    const u = new URL(trimmed);
    if (u.protocol !== 'http:' && u.protocol !== 'https:') return trimmed;
    // Strip every trailing slash and do NOT add one back: callers join with
    // base + "/api", so keeping a slash here produces "https://host//api".
    //
    // A while loop rather than a regex literal: this snippet sits inside a
    // template string, where a backslash in the trailing-slash pattern would be
    // eaten by the template and the output would not parse.
    let out = u.toString();
    while (out.endsWith('/')) out = out.slice(0, -1);
    return out;
  } catch {
    return trimmed;
  }
};

/** The user's self-hosted server URL, remembered even while disconnected. */
export const getCustomServerUrl = (): string | null => {
  const stored = readStoredSetting(CUSTOM_SERVER_URL_KEY);
  // Normalise on read as well as on write: an address stored by an earlier
  // build has no slash, and re-entering it should not be needed to fix that.
  return stored ? normalizeServerUrl(stored) : null;
};

/**
 * Whether the app is pointed at that server right now. Disconnecting clears only
 * this switch, so the address survives and a reconnect is one click — and an
 * address stored by a build that predates the switch still counts as enabled,
 * because only the explicit 'false' turns it off.
 */
export const isCustomServerEnabled = (): boolean =>
  readStoredSetting(CUSTOM_SERVER_ENABLED_KEY) !== 'false';

/**
 * Everything a self-hosted deployment replaces. One origin covers all three by
 * default: a Readest server serves the web app, the API and the Node API from
 * the same host.
 */
export const getCustomServerConfig = (): ReadestRuntimeConfig | null => {
  const url = getCustomServerUrl();
  if (!url || !isCustomServerEnabled()) return null;
  const anonKey = readStoredSetting(CUSTOM_SERVER_ANON_KEY);
  return {
    apiBaseUrl: url,
    nodeBaseUrl: url,
    supabaseUrl: url,
    ...(anonKey ? { supabaseAnonKey: anonKey } : {}),
  };
};

export const getRuntimeConfig = (): ReadestRuntimeConfig | undefined => {
  if (typeof window === 'undefined') return undefined;
  // Whatever upstream resolves on its own — on a cached load that is the config
  // the last page load saved — the stored server still wins.
  const base = ${base};
  const custom = getCustomServerConfig();
  if (!custom) return base;
  return { ...base, ...custom };
};`;

/**
 * The self-hosted entry is a second-level page — a row in the Custom list that
 * pushes into a sub-page — and it mirrors the WebDAV panel: while no server is
 * configured it is that panel's connect form (filled Connect button, probe,
 * toasts), and once one is it is the connected view with a Disconnect button.
 *
 * The anon-key field is a secret, so it is masked by default and carries the
 * WebDAV panel's eye toggle — the same icons, the same aria-label, the same
 * button treatment — because the key sits on screen while a server is set up.
 *
 * `SENTINEL_SELF_HOSTED` marks the generated page and `PANEL_STATE_SENTINEL` the
 * state block; together they are both the "already patched" test and how a tree
 * carrying an earlier revision of this patch is recognised instead of being
 * patched twice.
 */

/* --------------------------------------------------------------- 补丁 */

function patchAccessModule(root) {
  const file = path.join(root, 'apps', 'readest-app', 'src', 'utils', 'access.ts');
  const { text: original, eol } = readText(file);
  let text = original;

  if (text.includes(SENTINEL_GATE)) {
    log('access.ts: entitlement gate already patched');
  } else {
    text = replaceOnce(text, GATE_ANCHOR, GATE_REPLACEMENT, 'access.ts/isCustomizationAllowed');
    log('access.ts: premium gates open only while a self-hosted server is connected');
  }

  if (text.includes(SENTINEL_MARKER)) {
    log('access.ts: build marker already present');
  } else {
    text = `${text.trimEnd()}\n${BUILD_MARKER_BLOCK}`;
    log('access.ts: added the __READEST_UNLOCKED__ build marker');
  }

  if (text !== original) writeText(file, text, eol);
}

/* ----------------------------------------------------------------- patch 3 */

function patchAppConstants(root) {
  const file = path.join(root, 'apps', 'readest-app', 'src', 'services', 'constants.ts');
  const { text: original, eol } = readText(file);

  // Already done: re-running must be a no-op rather than an anchor mismatch,
  // because one of the rewrites below changes a value's quote style. The
  // sentinel is part of the test, so a tree patched by an earlier revision of
  // this script is brought up to date instead of being skipped.
  if (
    original.includes(RELEASE_DOWNLOAD_BASE) &&
    original.includes(SENTINEL_CONSTANTS) &&
    !original.includes('download.readest.com')
  ) {
    if (original.includes(NIGHTLY_MANIFEST_URL)) {
      log('constants.ts: already points at this project');
      return;
    }
    fail(
      'constants.ts carries an earlier revision of the updater URLs (no Nightly Build nightly channel).\n' +
        '  Restore the file and run this script again:\n' +
        `    git -C ${root} checkout -- apps/readest-app/src/services/constants.ts`,
    );
  }

  let text = original;

  const rewrites = [
    {
      label: 'update manifest base URL',
      pattern: /const LATEST_DOWNLOAD_BASE_URL = '[^']*';/,
      replacement: `${SENTINEL_CONSTANTS}\nconst LATEST_DOWNLOAD_BASE_URL = '${RELEASE_DOWNLOAD_BASE}';`,
    },
    {
      // The nightly channel is this project's daily Nightly Build: a fixed tag, so
      // the manifest lives under that release rather than under `latest`, which
      // always points at the numbered release. The quote class accepts both
      // forms so a second run recognises its own output.
      label: 'nightly manifest URL',
      pattern: /export const READEST_NIGHTLY_UPDATER_FILE = [`'][^`']*[`'];/,
      replacement: `export const READEST_NIGHTLY_UPDATER_FILE = '${NIGHTLY_MANIFEST_URL}';`,
    },
    {
      label: 'updater public key',
      pattern: /export const READEST_UPDATER_PUBKEY =\s*'[^']*';/,
      replacement: `export const READEST_UPDATER_PUBKEY =\n  '${UPDATER_PUBKEY}';`,
    },
    {
      label: 'download page URL',
      pattern: /export const DOWNLOAD_READEST_URL = '[^']*';/,
      replacement: `export const DOWNLOAD_READEST_URL = '${RELEASES_URL}';`,
    },
  ];

  for (const { label, pattern, replacement } of rewrites) {
    if (!pattern.test(text)) {
      fail(`constants.ts: ${label} not found; upstream changed these URLs. Update tools/unlock.mjs.`);
    }
    text = text.replace(pattern, () => replacement);
  }

  if (text !== original) writeText(file, text, eol);

  // The invariant that matters: nothing may still reach upstream's release host.
  if (/download\.readest\.com/.test(text)) {
    fail('constants.ts still references download.readest.com after patching');
  }
  log('constants.ts: update, changelog and download URLs point at this project');
}

/**
 * The two repository links in the notice name the project, not the `owner/name`
 * slug it lives under. A tree patched by an earlier revision of this script
 * already carries the notice with the old labels — there is no upstream text
 * left to anchor on — so the labels are repaired in place.
 */

function patchCosmeticUi(root) {
  const skipped = [];
  for (const patch of COSMETIC_PATCHES) {
    const file = path.join(root, ...patch.file);
    const { text: original, eol } = readText(file);
    if (original.includes(patch.sentinel)) {
      log(`${patch.label}: already patched`);
      continue;
    }
    const occurrences = original.split(patch.anchor).length - 1;
    if (occurrences !== 1) {
      skipped.push(patch.label);
      warn(
        `${patch.label}: anchor not found (${occurrences} matches); cosmetic patch skipped. ` +
          'The feature still works, but the chip or upgrade entry may remain visible.',
      );
      continue;
    }
    writeText(file, original.replace(patch.anchor, patch.replacement), eol);
    log(`${patch.label}: hidden`);
  }
  return skipped;
}

/* ------------------------------------- Android updater keys are per ABI, too */

/**
 * Upstream's Android updater maps a device arch to a single manifest key, and
 * since 0.12.16 it ships that map itself (`getAndroidPlatformKey`): aarch64 and
 * arm get a key of their own and every other arch answers `android-legacy`, the
 * one APK upstream publishes for the rest.
 *
 * This project publishes one APK per ABI instead, so a key it never publishes has
 * to mean "this device gets no update" rather than "take the legacy package" —
 * and x86_64 / x86 have packages of their own. Because upstream now uses the same
 * helper name, `getAndroidPlatformKey` alone cannot say whether this patch is in
 * place; the map below is what identifies it.
 */

function patchServerUrlSetting(root) {
  /* runtimeConfig.ts: accept a node base URL, then honour the stored override */
  const configFile = path.join(root, 'apps', 'readest-app', 'src', 'services', 'runtimeConfig.ts');
  const { text: configSource0, eol: configEol } = readText(configFile);
  let configSource = configSource0;

  if (configSource.includes('nodeBaseUrl?: string;')) {
    log('runtimeConfig.ts: runtime config already accepts a node base URL');
  } else {
    configSource = replaceOnce(
      configSource,
      RUNTIME_CONFIG_TYPE_ANCHOR,
      `  apiBaseUrl?: string;\n  nodeBaseUrl?: string;`,
      'runtimeConfig.ts/ReadestRuntimeConfig',
    );
    log('runtimeConfig.ts: runtime config accepts a node base URL');
  }

  if (configSource.includes(`${MARKER} keys shared with the Settings entry`)) {
    log('runtimeConfig.ts: server override already present');
  } else {
    const variant = RUNTIME_CONFIG_VARIANTS.find((candidate) =>
      configSource.includes(candidate.anchor),
    );
    if (!variant) {
      fail(
        'runtimeConfig.ts/getRuntimeConfig: anchor not found in any known shape. ' +
          'Upstream changed this code; update tools/unlock.mjs.\n' +
          RUNTIME_CONFIG_VARIANTS.map(
            (candidate) =>
              `  --- expected anchor ---\n${candidate.anchor}\n  -----------------------`,
          ).join('\n'),
      );
    }
    configSource = replaceOnce(
      configSource,
      variant.anchor,
      runtimeConfigReplacement(variant.base),
      'runtimeConfig.ts/getRuntimeConfig',
    );
    log('runtimeConfig.ts: a configured server redirects the API, the Node API and the account backend');
  }

  if (configSource !== configSource0) writeText(configFile, configSource, configEol);

  /* environment.ts: getNodeBaseUrl has no runtime-config branch upstream */
  const envFile = path.join(root, 'apps', 'readest-app', 'src', 'services', 'environment.ts');
  const { text: envSource0, eol: envEol } = readText(envFile);
  let envSource = envSource0;
  const nodeAnchor = `export const getNodeBaseUrl = () =>
  process.env['NEXT_PUBLIC_NODE_BASE_URL'] ?? READEST_NODE_BASE_URL;`;

  if (envSource.includes(`${MARKER} node base URL`)) {
    log('environment.ts: node base override already present');
  } else {
    envSource = replaceOnce(
      envSource,
      nodeAnchor,
      `export const getNodeBaseUrl = () =>
  // ${MARKER} node base URL, so a self-hosted server is not bypassed for the
  // endpoints that go through the Node runtime.
  getRuntimeConfig()?.nodeBaseUrl ??
  process.env['NEXT_PUBLIC_NODE_BASE_URL'] ??
  READEST_NODE_BASE_URL;`,
      'environment.ts/getNodeBaseUrl',
    );
    writeText(envFile, envSource, envEol);
    log('environment.ts: the Node API follows the configured server');
  }

  /* deeplink.ts: annotation links should point at the configured server */
  const linkFile = path.join(root, 'apps', 'readest-app', 'src', 'utils', 'deeplink.ts');
  const { text: linkSource0, eol: linkEol } = readText(linkFile);
  let linkSource = linkSource0;

  if (linkSource.includes(`${MARKER} annotation links`)) {
    log('deeplink.ts: annotation links already follow the configured server');
  } else {
    linkSource = replaceOnce(
      linkSource,
      `  const base = \`\${READEST_WEB_BASE_URL}\${ANNOTATION_PATH_PREFIX}\${bookHash}/annotation/\${noteId}\`;`,
      `  // ${MARKER} annotation links follow whichever server this build talks to.
  const base = \`\${getBaseUrl()}\${ANNOTATION_PATH_PREFIX}\${bookHash}/annotation/\${noteId}\`;`,
      'deeplink.ts/buildAnnotationWebUrl',
    );
    linkSource = replaceOnce(
      linkSource,
      `import { READEST_WEB_BASE_URL } from '@/services/constants';`,
      `import { getBaseUrl } from '@/services/environment';`,
      'deeplink.ts/import',
    );
    writeText(linkFile, linkSource, linkEol);
    log('deeplink.ts: annotation links follow the configured server');
  }

  const panelFile = path.join(root, 'apps', 'readest-app', 'src', 'components', 'settings', 'MiscPanel.tsx');
  const { text: panelSource, eol: panelEol } = readText(panelFile);

  // The entry gained a second-level page in a later revision of this patch, and an
  // earlier one of those revisions cannot be upgraded in place — its upstream
  // anchors are gone — so it is reported instead of being patched twice.
  if (panelSource.includes(SENTINEL_SELF_HOSTED) && panelSource.includes('const handleConnect =')) {
    if (panelSource.includes('MdVisibilityOff')) {
      log('MiscPanel.tsx: self-hosted sub-page already present');
      return;
    }
    fail(
      'MiscPanel.tsx carries the self-hosted page without the anon-key visibility toggle.\n' +
        '  Restore the file and run this script again:\n' +
        `    git -C ${root} checkout -- apps/readest-app/src/components/settings/MiscPanel.tsx\n` +
        '  (This checkout is for local verification only; CI always starts from upstream.)',
    );
  }
  if (
    panelSource.includes(SENTINEL_SELF_HOSTED) ||
    panelSource.includes(PANEL_STATE_SENTINEL) ||
    panelSource.includes('settings.custom.serverUrl')
  ) {
    fail(
      'MiscPanel.tsx carries an earlier revision of this patch, which cannot be upgraded in place.\n' +
        '  Restore the file and run this script again:\n' +
        `    git -C ${root} checkout -- apps/readest-app/src/components/settings/MiscPanel.tsx\n` +
        '  (This checkout is for local verification only; CI always starts from upstream.)',
    );
  }

  let panel = replaceOnce(panelSource, PANEL_ICONS_ANCHOR, PANEL_ICONS, 'MiscPanel.tsx/icons');
  panel = replaceOnce(panel, PANEL_IMPORT_ANCHOR, PANEL_IMPORTS, 'MiscPanel.tsx/imports');

  const stateAnchor = `  const [inputFocusInAndroid, setInputFocusInAndroid] = useState(false);`;
  const jsxAnchor = `        'settings.custom.readerUiCss',
      )}
    </div>
  );
};`;

  const jsxReplacement = `        'settings.custom.readerUiCss',
      )}

${PANEL_ROW}    </div>
  );
};`;

  panel = replaceOnce(panel, stateAnchor, `${stateAnchor}\n${PANEL_STATE_BLOCK}`, 'MiscPanel.tsx/state');
  panel = replaceOnce(panel, jsxAnchor, jsxReplacement, 'MiscPanel.tsx/serverUrlRow');
  panel = replaceOnce(
    panel,
    PANEL_RETURN_ANCHOR,
    `${PANEL_SUB_PAGE}${PANEL_RETURN_ANCHOR}`,
    'MiscPanel.tsx/subPage',
  );

  writeText(panelFile, panel, panelEol);
  log('MiscPanel.tsx: the Self-hosted entry opens a second-level page');
}

/* ------------------------------------------------------------ translations */

/**
 * The strings the self-hosted entry adds that no locale carries yet. Everything
 * else on that page reuses keys that are already translated ("Custom", "Server
 * URL", "Connect", "Disconnect", "Connected", "Not connected", "Disconnected",
 * "Failed to connect", "Network error", "Unexpected server response", "Tips").
 *
 * The app translates by content: the English string is the key, so a locale
 * without an entry renders the key itself rather than a placeholder or a blank.
 * That is why only the locales that would otherwise read English are listed —
 * inventing translations for all 36 would be guesswork.
 */

function patchTranslations(root) {
  for (const [locale, entries] of Object.entries(SERVER_TRANSLATIONS)) {
    const file = path.join(
      root,
      'apps',
      'readest-app',
      'public',
      'locales',
      locale,
      'translation.json',
    );
    if (!existsSync(file)) {
      warn(`translations: ${locale} has no translation.json; skipping`);
      continue;
    }

    const raw = readFileSync(file, 'utf8');
    const missing = Object.entries(entries).filter(
      ([key]) => !raw.includes(JSON.stringify(key)),
    );
    if (missing.length === 0) {
      log(`translations: ${locale} already carries the server strings`);
      continue;
    }

    const eol = raw.includes('\r\n') ? '\r\n' : '\n';
    const lines = raw.split(/\r?\n/);
    if (lines[0]?.trim() !== '{') {
      warn(`translations: ${locale}/translation.json does not open with '{'; skipping`);
      continue;
    }

    // The file is a flat key/value map whose order carries no meaning, so the
    // new entries go straight after the opening brace.
    lines.splice(
      1,
      0,
      ...missing.map(([key, value]) => `  ${JSON.stringify(key)}: ${JSON.stringify(value)},`),
    );
    const patched = lines.join(eol);

    try {
      JSON.parse(patched);
    } catch (err) {
      warn(`translations: ${locale} would become invalid JSON (${err.message}); skipping`);
      continue;
    }

    writeFileSync(file, patched, 'utf8');
    log(`translations: ${locale} gained ${missing.length} server string(s)`);
  }
}

/* ------------------------------------------------- cosmetic UI (best effort) */

/**
 * The upgrade entry and the premium chips are driven by the *plan* rather than
 * by the entitlement helper, so the semantic patch does not remove them. They
 * are purely cosmetic — the underlying controls work regardless — so a moved
 * anchor warns instead of failing the run. Refusing to ship a working build
 * over a stray badge would be the wrong trade.
 */


/* ------------------------------------------------------- 自托管专属补丁 */

/**
 * 关掉 PostHog。
 *
 * 上游的 posthogKey 有一段 atob(NEXT_PUBLIC_DEFAULT_POSTHOG_KEY_BASE64) 兜底，
 * 那是官方的项目 key，编进产物后任何自托管实例都会往 us.i.posthog.com 发数据。
 * 自托管部署没有理由把使用数据交给第三方，而且内网或受限网络里这些请求会
 * 失败重试，控制台刷出一串 ERR_BLOCKED_BY_CLIENT。
 *
 * 判据用 NEXT_PUBLIC_SELF_HOSTED：它在构建时就内联成字面量，不受运行环境影响，
 * 也就绕开了 NEXT_PUBLIC_* 运行时改不动的老问题。
 *
 * 插在 process.env 读取之前，让 posthogKey / posthogUrl 直接是空串，
 * initPostHog() 里的 !posthogKey 分支随即短路 —— 连 SDK 都不会加载。
 */
function patchPostHog(root) {
  const file = path.join(root, 'apps', 'readest-app', 'src', 'context', 'PHContext.tsx');
  const { text: original, eol } = readText(file);

  if (original.includes(SENTINEL_TELEMETRY)) {
    log('PHContext.tsx: telemetry already disabled for self-hosted');
    return;
  }

  // The anchor has to span both constants. Matching only the first two lines of
  // posthogUrl left its atob fallback and the whole posthogKey block behind,
  // which produced a duplicate `const posthogKey` and a compile error.
  const anchor = `const posthogUrl =
  process.env['NEXT_PUBLIC_POSTHOG_HOST'] ||
  atob(process.env['NEXT_PUBLIC_DEFAULT_POSTHOG_URL_BASE64']!);
const posthogKey =
  process.env['NEXT_PUBLIC_POSTHOG_KEY'] ||
  atob(process.env['NEXT_PUBLIC_DEFAULT_POSTHOG_KEY_BASE64']!);`;
  if (!original.includes(anchor)) {
    warn('PHContext.tsx: posthogUrl anchor not found; telemetry stays on');
    return;
  }

  const replacement = `// ${SENTINEL_TELEMETRY}
// A self-hosted deployment sends nothing to PostHog. The key below used to fall
// back to the upstream project's own token baked in at build time, so every
// self-hosted instance reported usage to a third party — and on networks that
// block that host the SDK retried in a loop.
const SELF_HOSTED_BUILD = process.env['NEXT_PUBLIC_SELF_HOSTED'] === 'true';

const posthogUrl = SELF_HOSTED_BUILD
  ? ''
  : process.env['NEXT_PUBLIC_POSTHOG_HOST'] ||
  atob(process.env['NEXT_PUBLIC_DEFAULT_POSTHOG_URL_BASE64']!);
// The key has to be blanked too, not just the host. initPostHog() short-circuits
// on !posthogKey, so an empty host with a real key still initialises the SDK —
// which then posts to a relative /e and every one of those lands on this server
// as a 404.
const posthogKey = SELF_HOSTED_BUILD
  ? ''
  : process.env['NEXT_PUBLIC_POSTHOG_KEY'] ||
  atob(process.env['NEXT_PUBLIC_DEFAULT_POSTHOG_KEY_BASE64']!);`;

  writeText(file, original.replace(anchor, replacement), eol);
  log('PHContext.tsx: telemetry disabled for self-hosted builds');
}

/**
 * 让网页版能显示封面。
 *
 * WebAppService.readFile 只查 IndexedDB：网页版的书是同步下来的元数据，封面
 * 文件不在本地，于是 reject，getBlobURL 捕获后把原始相对路径当图片地址返回，
 * 浏览器去请求 /Readest/Books/.../cover.png，落到前端路由上 404。
 *
 * 这里在 getImageURL 上加一段回退：本地读不到时，用存储接口把封面取回来。
 * 走的是 /api/storage/blob/<key>，和服务端下载同一条路，鉴权、范围请求都复用。
 *
 * 只在 path 不是 http(s) 绝对地址时接管 —— 已经是远程地址的封面不需要再包一层。
 */
function patchWebCoverImage(root) {
  const file = path.join(root, 'apps', 'readest-app', 'src', 'services', 'webAppService.ts');
  const { text: original, eol } = readText(file);

  if (original.includes(SENTINEL_COVER)) {
    log('webAppService.ts: remote cover fallback already present');
    return;
  }

  const anchor = `  async getImageURL(path: string) {
    return await this.getBlobURL(path, 'None');
  },`;
  if (!original.includes(anchor)) {
    warn('webAppService.ts: getImageURL anchor not found; covers stay local-only');
    return;
  }

  const replacement = `  async getImageURL(path: string) {
    const local = await this.getBlobURL(path, 'None');
    // getBlobURL hands back the input unchanged when IndexedDB has no entry,
    // which is the normal case on web: the cover lives on the server, not in
    // this browser's storage.
    if (local !== path) return local;
    // ${SENTINEL_COVER}
    if (/^https?:\\/\\//i.test(path)) return path;
    try {
      return getAPIBaseUrl() + '/storage/blob/' + path.replace(/^\\/+/, '');
    } catch {
      return local;
    }
  },`;

  // getAPIBaseUrl has to be in scope before the new body can compile. The file
  // already imports { isPWA } from './environment', so that line is the anchor
  // we grow rather than hard-coding the whole import block.
  let patched = original.replace(anchor, replacement);
  if (!patched.includes("from '@/services/environment'") && !patched.includes("getAPIBaseUrl } from './environment'")) {
    const importAnchor = /^import \{ isPWA \} from '\.\/environment';$/m.exec(patched);
    if (importAnchor) {
      patched = patched.replace(
        importAnchor[0],
        "import { getAPIBaseUrl, isPWA } from './environment';",
      );
    } else {
      warn('webAppService.ts: import anchor not found; cover fallback may not compile');
    }
  }

  writeText(file, patched, eol);
  log('webAppService.ts: remote cover fallback added');
}

/**
 * 没有封面时不要发出会 404 的请求。
 *
 * getCoverImageBlobUrl 走 getBlobURL，而后者在 IndexedDB 没有内容时把入参原样
 * 返回（catch 分支的 `return path`）。网页版的书是从服务端同步下来的元数据，
 * 封面文件并不在本机，于是这个相对路径被当成图片地址放进 <img src>，浏览器按
 * 页面同源去请求 /Readest/Books/<hash>/cover.png，落到前端路由上得到 404，
 * 控制台里就是那条红色的 cover.png。
 *
 * 返回空串让调用方知道"没有封面"：BookCover 的 coverImageUrl 为空时直接画
 * 标题占位块，不再挂 <img>。
 */
function patchCoverMissingUrl(root) {
  const file = path.join(root, 'apps', 'readest-app', 'src', 'services', 'bookService.ts');
  if (!existsSync(file)) {
    warn('bookService.ts: not found; missing covers will still 404');
    return;
  }
  const { text: original, eol } = readText(file);

  if (original.includes(SENTINEL_COVER_MISSING)) {
    log('bookService.ts: missing-cover fallback already present');
    return;
  }

  const anchor = `export async function getCoverImageBlobUrl(ctx: CoverContext, book: Book): Promise<string> {
  return ctx.fs.getBlobURL(\`\${ctx.localBooksDir}/\${getCoverFilename(book)}\`, 'None');
}`;
  if (!original.includes(anchor)) {
    warn('bookService.ts: getCoverImageBlobUrl anchor not found; missing covers will still 404');
    return;
  }

  const replacement = `export async function getCoverImageBlobUrl(ctx: CoverContext, book: Book): Promise<string> {
  const path = \`\${ctx.localBooksDir}/\${getCoverFilename(book)}\`;
  const url = await ctx.fs.getBlobURL(path, 'None');
  // ${SENTINEL_COVER_MISSING}
  // getBlobURL hands back its input when the file is not in local storage, which
  // on web is the normal case: the cover lives on the server. Returning that
  // path makes the caller render an <img> for a URL that 404s; an empty string
  // makes BookCover draw its placeholder instead.
  return url === path ? '' : url;
}`;

  writeText(file, original.replace(anchor, replacement), eol);
  log('bookService.ts: missing covers no longer 404');
}

/**
 * 让 getURL 也返回服务端地址。
 *
 * 上面两处覆盖的是 getBlobURL 和 getCoverImageBlobUrl。阅读器里还有一条封面
 * 请求走的是 fs.getURL，而 WebAppService.getURL 在 path 不是 http(s) 时会把
 * 路径字符串本身包成 Blob —— 拿到一个"内容是路径文本"的 blob URL，图片画不
 * 出来，浏览器还可能按路径去请求同源地址，于是 /Readest/Books/<hash>/cover.png
 * 落到前端路由上 404。
 *
 * 网页版的文件本来就在服务端，直接给存储接口的地址。
 */
function patchCoverUrlFromServer(root) {
  const file = path.join(root, 'apps', 'readest-app', 'src', 'services', 'webAppService.ts');
  const { text: original, eol } = readText(file);

  if (original.includes(SENTINEL_COVER_URL)) {
    log('webAppService.ts: getURL fallback already present');
    return;
  }

  const anchor = `  getURL(path: string) {
    if (isValidURL(path)) {
      return path;
    } else {
      return URL.createObjectURL(new Blob([path]));
    }
  },`;
  if (!original.includes(anchor)) {
    warn('webAppService.ts: getURL anchor not found; reader covers may still 404');
    return;
  }

  const replacement = `  getURL(path: string) {
    // ${SENTINEL_COVER_URL}
    // Wrapping a bare path in a Blob used to yield a "blob URL whose content is
    // the path text" — a broken image. On web the file is not local; it lives on
    // the server, so answer with the storage URL.
    if (isValidURL(path)) return path;
    if (path.startsWith('blob:') || path.startsWith('data:')) return path;
    const base = getAPIBaseUrl();
    return base + '/storage/blob/' + path.replace(/^\\/+/, '');
  },`;

  writeText(file, original.replace(anchor, replacement), eol);
  log('webAppService.ts: getURL now serves covers from the server');
}

/* ------------------------------------------------------------------ main */

const root = parseRoot();
if (!existsSync(path.join(root, 'apps', 'readest-app'))) {
  fail(
    `not a Readest checkout (apps/readest-app not found): ${root}\n` +
      '  Clone readest/readest and run this script from its root, or pass --root.',
  );
}

log(`patching Readest checkout at ${root} (web)`);

patchAccessModule(root);
patchAppConstants(root);
patchCosmeticUi(root);
patchServerUrlSetting(root);
patchTranslations(root);
patchPostHog(root);
patchWebCoverImage(root);
patchCoverMissingUrl(root);
patchCoverUrlFromServer(root);

// 环境变量不靠 .env.local 传给镜像。
//
// Web 构建的脚本是 `dotenv -e .env.web -- next build`，只显式加载 .env.web；
// 而且上游 .dockerignore 排除了 `.env*.local` —— 镜像构建时该文件根本不存在。
// 写它只能让本地 `pnpm dev-web` 生效，对镜像无效，写了反而误导。
//
// 镜像构建请用 Docker build-args（见 client/recipe/Dockerfile.web）：
//   NEXT_PUBLIC_APP_PLATFORM=web
//   NEXT_PUBLIC_SELF_HOSTED=true / SELF_HOSTED=true
//   NEXT_PUBLIC_STORAGE_FIXED_QUOTA / NEXT_PUBLIC_TRANSLATION_FIXED_QUOTA
const localEnv = path.join(root, 'apps', 'readest-app', '.env.local');
if (!existsSync(localEnv)) {
  writeFileSync(
    localEnv,
    [
      '# 仅用于本地 dev-web；镜像构建读 Docker build-args，不读这个文件。',
      'NEXT_PUBLIC_SELF_HOSTED=true',
      'SELF_HOSTED=true',
      'NEXT_PUBLIC_STORAGE_FIXED_QUOTA=53687091200',
      'NEXT_PUBLIC_TRANSLATION_FIXED_QUOTA=500000',
      '',
    ].join('\n'),
    'utf8',
  );
  log('apps/readest-app/.env.local: written for local dev only');
} else {
  log('apps/readest-app/.env.local: already present');
}

log('done: this checkout will build the web app without premium gates');
