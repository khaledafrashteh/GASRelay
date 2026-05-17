# GASRelay - پل V2Ray از طریق Google Apps Script

یک راه‌حل bypass سانسور با سرعت بالا که:
- ترافیک را **از طریق زیرساخت Google** رد می‌کند (domain fronting)
- کاربر فقط **یک لینک V2Ray** می‌گیرد و import می‌کند
- با **3x-ui** یکپارچه می‌شود برای مدیریت کاربران
- **چند برابر سریع‌تر** از GooseRelayVPN است

---

## 🏗️ معماری

```
کاربر (ایران)
    │
    │  V2Ray/VLESS link
    ▼
┌─────────────┐
│ V2Ray Client│  (v2rayN / Hiddify / Nekoray)
│ روی گوشی/PC│
└──────┬──────┘
       │ WebSocket over HTTPS
       │ SNI: www.google.com
       │ Host: script.google.com
       ▼
┌─────────────────────┐
│  Google Edge IP     │  ← فیلترینگ ایران فقط این را می‌بیند
│  (216.239.x.x)      │    که ارتباط با Google است
└──────┬──────────────┘
       │
       ▼
┌─────────────────────┐
│  Google Apps Script │  ← یک script ساده که فقط forward می‌کند
│  (رایگان، بی‌نهایت)│    هیچ‌وقت plaintext نمی‌بیند
└──────┬──────────────┘
       │ HTTP POST/GET
       │ با X-Auth-Key
       ▼
┌─────────────────────┐
│  GASRelay Bridge    │  ← این پروژه (روی سرور خارج)
│  (سرور خارج کشور)  │    بین Apps Script و Xray وساطت می‌کند
└──────┬──────────────┘
       │ WebSocket
       ▼
┌─────────────────────┐
│  Xray / 3x-ui       │  ← پنل مدیریت کاربران
│  (localhost)        │
└──────┬──────────────┘
       │
       ▼
     اینترنت آزاد 🌐
```

---

## ⚡ چرا سریع‌تر از GooseRelayVPN؟

| ویژگی | GooseRelayVPN | GASRelay |
|-------|---------------|----------|
| پروتکل client | SOCKS5 + Go binary | V2Ray لینک (import یک‌خطی) |
| رمزنگاری | AES-256-GCM جداگانه | داخل Xray (بهینه) |
| Session | بدون session | Session-based با buffer |
| Multiplexing | ندارد | ✅ mux با concurrency=8 |
| Downstream | Long-poll 8 ثانیه | Long-poll 22 ثانیه + coalescing |
| Load balancing | Round-robin script | Round-robin script + IP |
| راه‌اندازی کاربر | نصب binary + config | فقط import لینک |
| مدیریت کاربر | دستی | ✅ از طریق 3x-ui |

---

## 📦 نصب سرور

### پیش‌نیاز

- VPS لینوکس (Ubuntu 22.04 یا بالاتر)
- 3x-ui نصب شده: [راهنمای نصب 3x-ui](https://github.com/MHSanaei/3x-ui)
- Go 1.22+ (اسکریپت نصب خودکار می‌کند)

### نصب خودکار

```bash
# دانلود و اجرا
curl -fsSL https://raw.githubusercontent.com/YOUR_REPO/GASRelay/main/scripts/install.sh | bash

# یا با تنظیمات دلخواه:
SECRET_KEY=my_secret BRIDGE_PORT=10001 XRAY_PORT=10000 bash install.sh
```

پس از نصب:
- **Bridge** روی پورت `10001` (از اینترنت قابل دسترس)
- **Xray** روی پورت `10000` (فقط localhost)

### نصب دستی

```bash
# 1. کلون پروژه
git clone https://github.com/YOUR_REPO/GASRelay.git
cd GASRelay

# 2. Build bridge server
cd server
go mod tidy
go build -o gasrelay-bridge .
sudo cp gasrelay-bridge /opt/gasrelay/

# 3. تنظیمات
sudo cp bridge_config.json /opt/gasrelay/
sudo nano /opt/gasrelay/bridge_config.json
# مقادیر زیر را پر کنید:
#   xray_ws_addr: "127.0.0.1:10000"  (پورت Xray در 3x-ui)
#   secret_key: "کلید تصادفی قوی"

# 4. systemd
sudo cp scripts/gasrelay.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now gasrelay
```

---

## 🎛️ تنظیم 3x-ui

در پنل 3x-ui یک **Inbound** جدید بسازید:

| فیلد | مقدار |
|------|-------|
| Protocol | VLESS |
| Port | 10000 |
| Listen | 127.0.0.1 |
| Network | WebSocket |
| Path | /ws |
| Security | None (Xray داخلی TLS نمی‌خواهد) |

> **مهم:** Listen را روی `127.0.0.1` بگذارید، نه `0.0.0.0`!
> Bridge این inbound را به اینترنت expose می‌کند.

---

## 📜 راه‌اندازی Google Apps Script

### مرحله 1: ایجاد script

1. به [script.google.com](https://script.google.com) بروید
2. **New project** بزنید
3. کد `apps_script/Code.gs` را copy-paste کنید
4. مقادیر زیر را تنظیم کنید:

```javascript
const BRIDGE_URL = 'http://YOUR_SERVER_IP:10001';  // IP سرور شما
const SECRET_KEY = 'YOUR_SECRET_KEY_HERE';          // همان کلید در bridge_config.json
```

### مرحله 2: Deploy

1. **Deploy → New deployment**
2. Type: **Web app**
3. Execute as: **Me**
4. Who has access: **Anyone**
5. **Deploy** → Deployment ID را کپی کنید

### مرحله 3: تست

```bash
# Health check
curl "https://script.google.com/macros/s/YOUR_DEPLOYMENT_ID/exec?act=ping"
# باید: pong:TIMESTAMP برگرداند
```

---

## 👤 ایجاد لینک V2Ray برای کاربران

### با اسکریپت (پیشنهادی)

```bash
pip3 install requests
python3 scripts/config_gen.py

# تنظیم فایل config_gen.json که ساخته می‌شود:
nano config_gen.json
# panel_url, panel_user, panel_pass → اطلاعات 3x-ui
# script_ids → Deployment ID های Apps Script
# secret_key → همان کلید bridge

# تولید لینک
python3 scripts/config_gen.py
```

### دستی

فرمت لینک:
```
vless://UUID@216.239.38.120:443?
  type=ws&
  security=tls&
  host=script.google.com&
  sni=www.google.com&
  path=/macros/s/DEPLOYMENT_ID/exec?act=ws%26key=SECRET_KEY&
  fp=chrome&
  alpn=h2,http/1.1
#GASRelay
```

این لینک را در هر کلاینت V2Ray import کنید:
- **v2rayN** (ویندوز)
- **Hiddify** (اندروید/iOS/ویندوز)
- **Nekoray** (لینوکس/ویندوز)
- **Shadowrocket** (iOS)
- **v2rayNG** (اندروید)

---

## 🔧 تنظیمات bridge_config.json

```json
{
  "bind_addr": "0.0.0.0:10001",        // آدرس bridge (از اینترنت)
  "xray_ws_addr": "127.0.0.1:10000",   // آدرس Xray inbound
  "xray_ws_path": "/ws",               // WebSocket path (باید با 3x-ui یکی باشد)
  "secret_key": "...",                  // کلید امنیتی (با openssl rand -hex 32 بسازید)
  "session_timeout_sec": 300,          // timeout session (ثانیه)
  "buffer_size": 524288,               // اندازه buffer (بایت)
  "poll_timeout_sec": 25               // timeout long-poll downstream (ثانیه)
}
```

---

## 📊 چند Script برای ظرفیت بیشتر

هر Apps Script deployment محدودیت دارد (~20000 call/day). چند script deploy کنید و Deployment ID ها را در config_gen.json بگذارید:

```json
{
  "script_ids": [
    "DEPLOY_ID_1",
    "DEPLOY_ID_2",
    "DEPLOY_ID_3"
  ]
}
```

`config_gen.py` برای هر کاربر چند لینک می‌سازد که به script های مختلف اشاره می‌کنند. V2Ray client به صورت خودکار load balance می‌کند.

---

## 🔍 عیب‌یابی

```bash
# وضعیت bridge
systemctl status gasrelay
journalctl -u gasrelay -f

# تست bridge مستقیم
curl http://YOUR_SERVER_IP:10001/health

# تست Apps Script
curl "EXEC_URL?act=ping"

# تست اتصال bridge به Xray
curl -X POST http://localhost:10001/new \
  -H "X-Auth-Key: YOUR_SECRET_KEY"
```

### مشکلات رایج

| مشکل | راه‌حل |
|------|--------|
| `ERR:bridge_new_failed` | Xray inbound روی پورت 10000 راه‌اندازی نشده |
| `ERR:unauthorized` | SECRET_KEY در Script با bridge_config.json یکی نیست |
| timeout در Apps Script | DOWNSTREAM_TIMEOUT_SEC بیش از 25 است |
| کند بودن | چند Deployment ID اضافه کنید |

---

## 📄 لایسنس

MIT
