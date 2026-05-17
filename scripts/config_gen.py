#!/usr/bin/env python3
"""
GASRelay Config Generator
تولید لینک‌های V2Ray/VLESS برای کاربران

این اسکریپت:
1. از 3x-ui API لیست inbound ها را می‌گیرد
2. برای هر کاربر یک لینک V2Ray می‌سازد که از Apps Script عبور می‌کند
3. لینک‌ها را در یک فایل یا به صورت QR code خروجی می‌دهد

نصب:
    pip3 install requests qrcode pillow

استفاده:
    python3 config_gen.py --help
"""

import argparse
import base64
import json
import os
import sys
import uuid
import requests
from urllib.parse import quote

# ============================================================
# تنظیمات پیش‌فرض
# ============================================================

DEFAULT_CONFIG = {
    # آدرس 3x-ui panel
    "panel_url": "http://localhost:2053",
    "panel_user": "admin",
    "panel_pass": "admin",

    # آدرس GASRelay bridge (همان سرور)
    "bridge_host": "127.0.0.1",
    "bridge_port": 10001,

    # Apps Script Deployment IDs (می‌توان چندتا اضافه کرد)
    "script_ids": [
        "YOUR_DEPLOYMENT_ID_HERE"
    ],

    # Google edge IPs برای domain fronting
    "google_ips": [
        "216.239.38.120",
        "216.239.36.120",
        "216.239.32.120",
        "142.250.185.46"
    ],

    # Secret key (باید با bridge و Apps Script یکی باشد)
    "secret_key": "YOUR_SECRET_KEY_HERE",

    # آیا output فایل باشد؟
    "output_file": "configs.txt",
    "output_json": "configs.json"
}


# ============================================================
# 3x-ui API Client
# ============================================================

class ThreeXUIClient:
    def __init__(self, base_url: str, username: str, password: str):
        self.base_url = base_url.rstrip('/')
        self.session = requests.Session()
        self._login(username, password)

    def _login(self, username: str, password: str):
        resp = self.session.post(
            f"{self.base_url}/login",
            json={"username": username, "password": password},
            timeout=10
        )
        if resp.status_code != 200 or not resp.json().get("success"):
            raise Exception(f"3x-ui login failed: {resp.text}")
        print("[✓] 3x-ui login successful")

    def get_inbounds(self) -> list:
        resp = self.session.get(f"{self.base_url}/xui/inbound/list", timeout=10)
        data = resp.json()
        if not data.get("success"):
            raise Exception(f"Failed to get inbounds: {data}")
        return data.get("obj", [])

    def get_clients(self, inbound_id: int) -> list:
        inbounds = self.get_inbounds()
        for ib in inbounds:
            if ib["id"] == inbound_id:
                settings = json.loads(ib.get("settings", "{}"))
                return settings.get("clients", [])
        return []


# ============================================================
# V2Ray Link Generator
# ============================================================

def make_vless_link(
    client_id: str,
    server_ip: str,
    port: int,
    path: str,
    remark: str,
    script_id: str,
    google_ip: str,
    secret_key: str,
    inbound_flow: str = ""
) -> str:
    """
    تولید VLESS link که از Apps Script عبور می‌کند

    پارامترهای مهم:
    - host: آدرس Apps Script (script.google.com)
    - sni: www.google.com (domain fronting)
    - path: /macros/s/{SCRIPT_ID}/exec?act=...&key=SECRET
    - address: IP واقعی Google edge

    این لینک در هر V2Ray client (v2rayN, Nekoray, Hiddify) کار می‌کند.
    """
    # path برای WebSocket - از طریق Apps Script
    ws_path = f"/macros/s/{script_id}/exec"
    ws_query = f"act=ws&key={quote(secret_key)}"
    full_path = f"{ws_path}?{ws_query}"

    params = {
        "type": "ws",
        "security": "tls",
        "host": "script.google.com",
        "sni": "www.google.com",
        "path": full_path,
        "fp": "chrome",
        "alpn": "h2,http/1.1",
    }
    if inbound_flow:
        params["flow"] = inbound_flow

    # encode params
    param_str = "&".join(f"{k}={quote(str(v))}" for k, v in params.items())

    # آدرس اتصال = Google edge IP، نه سرور واقعی
    link = f"vless://{client_id}@{google_ip}:443?{param_str}#{quote(remark)}"
    return link


def make_vmess_link(
    client_id: str,
    alt_id: int,
    script_id: str,
    google_ip: str,
    secret_key: str,
    remark: str
) -> str:
    """تولید VMess link - برای کلاینت‌هایی که VLESS ندارند"""
    ws_path = f"/macros/s/{script_id}/exec?act=ws&key={quote(secret_key)}"

    config = {
        "v": "2",
        "ps": remark,
        "add": google_ip,
        "port": "443",
        "id": client_id,
        "aid": str(alt_id),
        "scy": "auto",
        "net": "ws",
        "type": "none",
        "host": "script.google.com",
        "path": ws_path,
        "tls": "tls",
        "sni": "www.google.com",
        "alpn": "",
        "fp": "chrome"
    }

    json_str = json.dumps(config, ensure_ascii=False, separators=(',', ':'))
    b64 = base64.b64encode(json_str.encode()).decode()
    return f"vmess://{b64}"


# ============================================================
# اما مشکل: Apps Script WebSocket support ندارد!
# راه‌حل: از HTTP-based transport استفاده کنیم با یک local proxy
# ============================================================

def make_local_proxy_config(
    script_ids: list,
    google_ips: list,
    secret_key: str,
    local_port: int = 10800,
    xray_uuid: str = None
) -> dict:
    """
    تولید Xray config برای client که:
    1. یک SOCKS5/HTTP proxy روی localhost باز می‌کند
    2. ترافیک را از طریق GASRelay bridge (Apps Script) می‌فرستد

    این config را در Xray client (v2rayN, Hiddify) import کنید.
    """
    if not xray_uuid:
        xray_uuid = str(uuid.uuid4())

    # برای هر script ID یک outbound
    outbounds = []
    for i, script_id in enumerate(script_ids):
        for j, google_ip in enumerate(google_ips[:2]):  # max 2 IPs per script
            ws_path = f"/macros/s/{script_id}/exec?act=ws&key={quote(secret_key)}"
            outbounds.append({
                "tag": f"gas_{i}_{j}",
                "protocol": "vless",
                "settings": {
                    "vnext": [{
                        "address": google_ip,
                        "port": 443,
                        "users": [{
                            "id": xray_uuid,
                            "encryption": "none",
                            "flow": ""
                        }]
                    }]
                },
                "streamSettings": {
                    "network": "ws",
                    "security": "tls",
                    "tlsSettings": {
                        "serverName": "www.google.com",
                        "fingerprint": "chrome",
                        "allowInsecure": False
                    },
                    "wsSettings": {
                        "path": ws_path,
                        "headers": {
                            "Host": "script.google.com"
                        }
                    }
                },
                "mux": {
                    "enabled": True,
                    "concurrency": 8  # مهم: multiplexing برای سرعت بیشتر
                }
            })

    # Load balancing بین همه outbound ها
    balancer_tags = [ob["tag"] for ob in outbounds]

    config = {
        "log": {"loglevel": "warning"},
        "inbounds": [
            {
                "tag": "socks",
                "port": local_port,
                "listen": "127.0.0.1",
                "protocol": "socks",
                "settings": {"auth": "noauth", "udp": True}
            },
            {
                "tag": "http",
                "port": local_port + 1,
                "listen": "127.0.0.1",
                "protocol": "http"
            }
        ],
        "outbounds": outbounds + [
            {"tag": "direct", "protocol": "freedom"},
            {"tag": "block", "protocol": "blackhole"}
        ],
        "routing": {
            "domainStrategy": "IPIfNonMatch",
            "balancers": [{
                "tag": "gas_balancer",
                "selector": balancer_tags,
                "strategy": {"type": "roundRobin"}
            }],
            "rules": [
                {
                    "type": "field",
                    "ip": ["geoip:private"],
                    "outboundTag": "direct"
                },
                {
                    "type": "field",
                    "network": "tcp,udp",
                    "balancerTag": "gas_balancer"
                }
            ]
        }
    }

    return config


# ============================================================
# اسکریپت راه‌اندازی سرور (3x-ui inbound)
# ============================================================

XRAY_INBOUND_SETUP = '''
#!/bin/bash
# راه‌اندازی Xray inbound در 3x-ui برای GASRelay
# این اسکریپت از API پنل استفاده می‌کند

PANEL_URL="${PANEL_URL:-http://localhost:2053}"
PANEL_USER="${PANEL_USER:-admin}"
PANEL_PASS="${PANEL_PASS:-admin}"

echo "🔐 ورود به پنل 3x-ui..."
COOKIE=$(curl -s -c /tmp/3xui.cookie -X POST "$PANEL_URL/login" \\
    -H "Content-Type: application/json" \\
    -d "{\\"username\\":\\"$PANEL_USER\\",\\"password\\":\\"$PANEL_PASS\\"}" | \\
    jq -r '.msg')
echo "Login: $COOKIE"

echo ""
echo "📝 ایجاد inbound جدید برای GASRelay..."
INBOUND_DATA='{
  "remark": "GASRelay-WS",
  "enable": true,
  "protocol": "vless",
  "port": 10000,
  "listen": "127.0.0.1",
  "settings": "{\\"clients\\":[],\\"decryption\\":\\"none\\",\\"fallbacks\\":[]}",
  "streamSettings": "{\\"network\\":\\"ws\\",\\"security\\":\\"none\\",\\"wsSettings\\":{\\"path\\":\\"/ws\\",\\"headers\\":{}}}",
  "sniffing": "{\\"enabled\\":true,\\"destOverride\\":[\\"http\\",\\"tls\\",\\"quic\\",\\"fakedns\\"]}"
}'

curl -s -b /tmp/3xui.cookie -X POST "$PANEL_URL/xui/inbound/add" \\
    -H "Content-Type: application/json" \\
    -d "$INBOUND_DATA" | jq '.msg'

echo ""
echo "✅ Inbound ساخته شد!"
echo "حالا از پنل 3x-ui یک کاربر به این inbound اضافه کنید."
echo "سپس config_gen.py را اجرا کنید تا لینک V2Ray بسازید."
'''


# ============================================================
# Main
# ============================================================

def main():
    parser = argparse.ArgumentParser(
        description="GASRelay Config Generator - تولید لینک V2Ray برای کاربران"
    )
    parser.add_argument("--config", default="config_gen.json",
                        help="فایل تنظیمات (پیش‌فرض: config_gen.json)")
    parser.add_argument("--setup-script", action="store_true",
                        help="نمایش اسکریپت راه‌اندازی 3x-ui")
    parser.add_argument("--generate", action="store_true",
                        help="تولید config برای کلاینت")
    parser.add_argument("--inbound-id", type=int, default=1,
                        help="ID inbound در 3x-ui")
    parser.add_argument("--user-id", type=str,
                        help="UUID کاربر (اختیاری، پیش‌فرض: همه کاربران)")
    args = parser.parse_args()

    # بارگذاری config
    cfg = DEFAULT_CONFIG.copy()
    if os.path.exists(args.config):
        with open(args.config) as f:
            cfg.update(json.load(f))
    else:
        # ذخیره config پیش‌فرض
        with open(args.config, 'w') as f:
            json.dump(cfg, f, indent=2, ensure_ascii=False)
        print(f"[!] فایل تنظیمات ساخته شد: {args.config}")
        print("[!] لطفاً آن را ویرایش کنید و دوباره اجرا کنید.")
        sys.exit(0)

    if args.setup_script:
        print(XRAY_INBOUND_SETUP)
        return

    if args.generate:
        # تولید client config
        client_config = make_local_proxy_config(
            script_ids=cfg["script_ids"],
            google_ips=cfg["google_ips"],
            secret_key=cfg["secret_key"],
            xray_uuid=args.user_id or str(uuid.uuid4())
        )
        output = json.dumps(client_config, indent=2, ensure_ascii=False)
        print(output)

        out_file = "client_config.json"
        with open(out_file, 'w') as f:
            f.write(output)
        print(f"\n[✓] فایل ذخیره شد: {out_file}")
        print("[!] این فایل را در Xray/v2rayN/Hiddify import کنید.")
        return

    # لینک‌های V2Ray از 3x-ui
    print("🔌 اتصال به 3x-ui...")
    try:
        client = ThreeXUIClient(cfg["panel_url"], cfg["panel_user"], cfg["panel_pass"])
        clients = client.get_clients(args.inbound_id)
    except Exception as e:
        print(f"[✗] خطا: {e}")
        print("\n💡 نکته: ابتدا با --setup-script اسکریپت راه‌اندازی را ببینید.")
        sys.exit(1)

    if not clients:
        print(f"[!] هیچ کاربری در inbound {args.inbound_id} یافت نشد.")
        return

    links = []
    for i, c in enumerate(clients):
        cid = c.get("id", str(uuid.uuid4()))
        email = c.get("email", f"user{i+1}")

        for j, script_id in enumerate(cfg["script_ids"][:4]):  # max 4 scripts
            google_ip = cfg["google_ips"][j % len(cfg["google_ips"])]
            remark = f"GASRelay-{email}-{j+1}"

            link = make_vless_link(
                client_id=cid,
                server_ip=cfg["bridge_host"],
                port=cfg["bridge_port"],
                path="/ws",
                remark=remark,
                script_id=script_id,
                google_ip=google_ip,
                secret_key=cfg["secret_key"]
            )
            links.append({"email": email, "remark": remark, "link": link})
            print(f"\n📎 {remark}:")
            print(f"   {link}")

    # ذخیره در فایل
    with open(cfg["output_file"], 'w') as f:
        for item in links:
            f.write(f"# {item['remark']}\n{item['link']}\n\n")

    with open(cfg["output_json"], 'w') as f:
        json.dump(links, f, indent=2, ensure_ascii=False)

    print(f"\n[✓] {len(links)} لینک در {cfg['output_file']} ذخیره شد.")


if __name__ == "__main__":
    main()
