/**
 * GASRelay - Google Apps Script Bridge
 * نسخه: 2.0
 *
 * مسیر ترافیک:
 *   V2Ray (ایران) → HTTPS Google Edge → این Script → GASRelay Bridge → Xray/3x-ui
 *
 * پروتکل (از طریق query params چون Apps Script به headers دسترسی ندارد):
 *   POST ?act=new&key=SECRET                    → ایجاد session جدید
 *   POST ?act=up&key=SECRET&sess=SESSION_ID     → upstream (client → server)
 *   GET  ?act=dn&key=SECRET&sess=SESSION_ID     → downstream long-poll (server → client)
 *   GET  ?act=ping                              → health check
 */

// ======================================================
// ⚙️  تنظیمات - این دو را پر کنید
// ======================================================

const BRIDGE_URL = 'http://YOUR_SERVER_IP:10001';
const SECRET_KEY = 'YOUR_SECRET_KEY_HERE';
const DOWNSTREAM_TIMEOUT_SEC = 22;

// ======================================================
// 📡  Handler اصلی
// ======================================================

function doPost(e) {
  try {
    const p = e.parameter || {};
    const act = p.act || '';

    if (act === 'ping') return txt('pong:' + Date.now());
    if (p.key !== SECRET_KEY) return txt('ERR:unauthorized');

    if (act === 'new') return handleNew();
    if (act === 'up')  return handleUpstream(e, p.sess);

    return txt('ERR:unknown');
  } catch (err) {
    return txt('ERR:' + err.toString());
  }
}

function doGet(e) {
  try {
    const p = e.parameter || {};
    const act = p.act || 'ping';

    if (act === 'ping') return txt('pong:' + Date.now());
    if (p.key !== SECRET_KEY) return txt('ERR:unauthorized');

    if (act === 'dn') return handleDownstream(p.sess);

    return txt('ERR:unknown');
  } catch (err) {
    return txt('ERR:' + err.toString());
  }
}

// ======================================================
// 🔌  ایجاد Session جدید
// ======================================================

function handleNew() {
  const resp = safeFetch(BRIDGE_URL + '/new', {
    method: 'post',
    contentType: 'application/json',
    payload: '{}',
    headers: { 'X-Auth-Key': SECRET_KEY }
  });

  if (!resp || resp.getResponseCode() !== 200) {
    const code = resp ? resp.getResponseCode() : 0;
    return txt('ERR:bridge_new_failed:' + code);
  }
  return txt(resp.getContentText().trim());
}

// ======================================================
// ⬆️  Upstream: Client → Bridge → Xray
// ======================================================

function handleUpstream(e, sessId) {
  if (!sessId) return txt('ERR:no_session');

  const payload = (e && e.postData && e.postData.contents) || '';
  if (!payload) return txt('OK');

  // base64 decode کن و به bridge بفرست
  let binaryData;
  try {
    binaryData = Utilities.base64Decode(payload);
  } catch(_) {
    return txt('ERR:bad_base64');
  }

  const resp = safeFetch(BRIDGE_URL + '/up?session=' + sessId, {
    method: 'post',
    contentType: 'application/octet-stream',
    payload: binaryData,
    headers: { 'X-Auth-Key': SECRET_KEY }
  });

  const code = resp ? resp.getResponseCode() : 0;
  if (code === 204 || code === 200) {
    const body = resp ? resp.getContent() : null;
    if (body && body.length > 0) {
      // sync downstream data همراه با پاسخ upstream
      return txt('DATA:' + Utilities.base64Encode(body));
    }
    return txt('OK');
  }

  return txt('ERR:up_failed:' + code);
}

// ======================================================
// ⬇️  Downstream: Xray → Bridge → Client (long-poll)
// ======================================================

function handleDownstream(sessId) {
  if (!sessId) return txt('ERR:no_session');

  const resp = safeFetch(
    BRIDGE_URL + '/dn?session=' + sessId + '&wait=' + DOWNSTREAM_TIMEOUT_SEC,
    {
      method: 'get',
      headers: { 'X-Auth-Key': SECRET_KEY },
      deadline: DOWNSTREAM_TIMEOUT_SEC + 5
    }
  );

  const code = resp ? resp.getResponseCode() : 0;

  if (code === 204 || !resp) return txt('');  // timeout, no data

  if (code === 200) {
    const body = resp.getContent();
    if (!body || body.length === 0) return txt('');
    return txt(Utilities.base64Encode(body));
  }

  return txt('ERR:dn_failed:' + code);
}

// ======================================================
// 🛠️  Helpers
// ======================================================

function safeFetch(url, options) {
  try {
    return UrlFetchApp.fetch(url, Object.assign({
      muteHttpExceptions: true,
      followRedirects: true,
      deadline: 30
    }, options));
  } catch (err) {
    Logger.log('fetch error: ' + err);
    return null;
  }
}

function txt(content) {
  return ContentService
    .createTextOutput(content || '')
    .setMimeType(ContentService.MimeType.TEXT);
}
