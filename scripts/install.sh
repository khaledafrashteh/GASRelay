#!/bin/bash
# ================================================================
# GASRelay - اسکریپت نصب خودکار سرور
# ================================================================
# نیازمندی: Ubuntu/Debian با 3x-ui از پیش نصب شده
#
# استفاده:
#   bash install.sh
#
# یا با تنظیمات:
#   SECRET_KEY=mysecret BRIDGE_PORT=10001 XRAY_PORT=10000 bash install.sh

set -e

# ============================================================
# تنظیمات
# ============================================================

INSTALL_DIR="/opt/gasrelay"
BRIDGE_PORT="${BRIDGE_PORT:-10001}"
XRAY_PORT="${XRAY_PORT:-10000}"
SECRET_KEY="${SECRET_KEY:-$(openssl rand -hex 32)}"
XRAY_WS_PATH="${XRAY_WS_PATH:-/ws}"
GO_VERSION="1.22.3"

# ============================================================
# رنگ‌ها
# ============================================================

GREEN='\033[0;32m'
YELLOW='\033[1;33m'
RED='\033[0;31m'
NC='\033[0m'
BOLD='\033[1m'

info()    { echo -e "${GREEN}[✓]${NC} $1"; }
warn()    { echo -e "${YELLOW}[!]${NC} $1"; }
error()   { echo -e "${RED}[✗]${NC} $1"; exit 1; }
header()  { echo -e "\n${BOLD}━━━ $1 ━━━${NC}"; }

# ============================================================
# شروع نصب
# ============================================================

header "GASRelay Bridge Server Installer"
echo "  BRIDGE_PORT: $BRIDGE_PORT"
echo "  XRAY_PORT:   $XRAY_PORT"
echo "  SECRET_KEY:  ${SECRET_KEY:0:8}..."

# بررسی root
[[ $EUID -ne 0 ]] && error "این اسکریپت باید با root اجرا شود"

# ============================================================
# 1. نصب Go (اگر نیاز باشد)
# ============================================================
header "نصب Go"

if ! command -v go &>/dev/null; then
    warn "Go یافت نشد، در حال نصب..."
    ARCH=$(uname -m)
    [[ "$ARCH" == "x86_64" ]] && GOARCH="amd64"
    [[ "$ARCH" == "aarch64" ]] && GOARCH="arm64"
    GOTAR="go${GO_VERSION}.linux-${GOARCH}.tar.gz"
    wget -q "https://go.dev/dl/$GOTAR" -O /tmp/$GOTAR
    tar -C /usr/local -xzf /tmp/$GOTAR
    export PATH="$PATH:/usr/local/go/bin"
    echo 'export PATH=$PATH:/usr/local/go/bin' >> /etc/profile
    info "Go ${GO_VERSION} نصب شد"
else
    info "Go از قبل نصب است: $(go version)"
fi

# ============================================================
# 2. Build سرور
# ============================================================
header "Build GASRelay Bridge"

mkdir -p "$INSTALL_DIR"
TMPDIR=$(mktemp -d)
cd "$TMPDIR"

# کپی فایل‌های سرور
cp -r /tmp/gasrelay_src/server/* . 2>/dev/null || true

# اگر کد در همین مسیر باشد
if [ -f "$(dirname $0)/../server/main.go" ]; then
    cp "$(dirname $0)/../server/main.go" .
    cp "$(dirname $0)/../server/go.mod" .
fi

go mod tidy
go build -o "$INSTALL_DIR/gasrelay-bridge" -ldflags="-s -w" .
info "Build موفق"

# ============================================================
# 3. ایجاد config
# ============================================================
header "ایجاد تنظیمات"

cat > "$INSTALL_DIR/bridge_config.json" << EOF
{
  "bind_addr": "0.0.0.0:${BRIDGE_PORT}",
  "xray_ws_addr": "127.0.0.1:${XRAY_PORT}",
  "xray_ws_path": "${XRAY_WS_PATH}",
  "secret_key": "${SECRET_KEY}",
  "session_timeout_sec": 300,
  "buffer_size": 524288,
  "poll_timeout_sec": 25
}
EOF

info "bridge_config.json ساخته شد"

# ============================================================
# 4. نصب systemd service
# ============================================================
header "راه‌اندازی سرویس"

cat > /etc/systemd/system/gasrelay.service << 'SERVICE'
[Unit]
Description=GASRelay Bridge Server
After=network.target

[Service]
Type=simple
WorkingDirectory=/opt/gasrelay
ExecStart=/opt/gasrelay/gasrelay-bridge /opt/gasrelay/bridge_config.json
Restart=always
RestartSec=3
StandardOutput=journal
StandardError=journal

[Install]
WantedBy=multi-user.target
SERVICE

systemctl daemon-reload
systemctl enable gasrelay
systemctl start gasrelay
sleep 2

if systemctl is-active --quiet gasrelay; then
    info "سرویس gasrelay فعال است"
else
    error "سرویس gasrelay راه‌اندازی نشد! لاگ: journalctl -u gasrelay"
fi

# ============================================================
# 5. تنظیم Firewall
# ============================================================
header "تنظیم Firewall"

if command -v ufw &>/dev/null; then
    ufw allow $BRIDGE_PORT/tcp comment "GASRelay Bridge" 2>/dev/null || true
    info "پورت $BRIDGE_PORT در UFW باز شد"
fi

# ============================================================
# 6. ایجاد 3x-ui inbound (اگر در دسترس باشد)
# ============================================================
header "تنظیم 3x-ui Inbound"

PANEL_URL="${PANEL_URL:-http://localhost:2053}"
PANEL_USER="${PANEL_USER:-admin}"
PANEL_PASS="${PANEL_PASS:-admin}"

# تلاش برای login
LOGIN_RESP=$(curl -s -c /tmp/3xui.cookie -X POST "$PANEL_URL/login" \
    -H "Content-Type: application/json" \
    -d "{\"username\":\"$PANEL_USER\",\"password\":\"$PANEL_PASS\"}" 2>/dev/null || echo '{"success":false}')

if echo "$LOGIN_RESP" | grep -q '"success":true'; then
    info "اتصال به 3x-ui موفق"

    # ایجاد inbound برای GASRelay
    INBOUND_RESP=$(curl -s -b /tmp/3xui.cookie -X POST "$PANEL_URL/xui/inbound/add" \
        -H "Content-Type: application/json" \
        -d "{
          \"remark\": \"GASRelay-WS\",
          \"enable\": true,
          \"protocol\": \"vless\",
          \"port\": $XRAY_PORT,
          \"listen\": \"127.0.0.1\",
          \"settings\": \"{\\\"clients\\\":[],\\\"decryption\\\":\\\"none\\\"}\",
          \"streamSettings\": \"{\\\"network\\\":\\\"ws\\\",\\\"security\\\":\\\"none\\\",\\\"wsSettings\\\":{\\\"path\\\":\\\"/ws\\\",\\\"headers\\\":{}}}\",
          \"sniffing\": \"{\\\"enabled\\\":true,\\\"destOverride\\\":[\\\"http\\\",\\\"tls\\\"]}\"
        }" 2>/dev/null || echo '{"success":false}')

    if echo "$INBOUND_RESP" | grep -q '"success":true'; then
        info "Inbound GASRelay-WS در 3x-ui ساخته شد (پورت $XRAY_PORT)"
    else
        warn "Inbound به صورت خودکار ساخته نشد، از پنل دستی بسازید"
    fi
else
    warn "اتصال به 3x-ui ممکن نشد، از پنل دستی inbound بسازید"
fi

# ============================================================
# خروجی نهایی
# ============================================================

SERVER_IP=$(curl -4 -s ifconfig.me 2>/dev/null || echo "YOUR_SERVER_IP")

echo ""
echo -e "${BOLD}━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━${NC}"
echo -e "${GREEN}${BOLD}✅ نصب GASRelay Bridge کامل شد!${NC}"
echo -e "${BOLD}━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━${NC}"
echo ""
echo "📋 اطلاعات مهم:"
echo "   IP سرور:     $SERVER_IP"
echo "   Bridge Port: $BRIDGE_PORT"
echo "   Xray Port:   $XRAY_PORT (localhost only)"
echo ""
echo "🔑 SECRET KEY (این را در Apps Script هم بذارید):"
echo "   $SECRET_KEY"
echo ""
echo "📝 مراحل بعدی:"
echo "   1. به پنل 3x-ui بروید و یک کاربر به inbound 'GASRelay-WS' اضافه کنید"
echo "   2. فایل apps_script/Code.gs را در Google Apps Script deploy کنید"
echo "      - BRIDGE_URL = 'http://$SERVER_IP:$BRIDGE_PORT'"
echo "      - SECRET_KEY = '$SECRET_KEY'"
echo "   3. از config_gen.py برای ساختن لینک V2Ray برای کاربران استفاده کنید"
echo ""
echo "🔍 وضعیت سرویس:"
echo "   systemctl status gasrelay"
echo "   journalctl -u gasrelay -f"
echo ""
echo -e "${BOLD}━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━${NC}"
