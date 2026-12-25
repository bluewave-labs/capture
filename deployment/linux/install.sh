#!/usr/bin/env bash
# Installs the latest Capture release from GitHub and registers it as a
# systemd service.
#
# Usage:
#   sudo bash install.sh
#   sudo bash install.sh --api-secret "your-secret-key"
#   sudo bash install.sh --api-secret "your-secret-key" --port 8080 --listen 127.0.0.1
#   sudo bash install.sh --api-secret "your-secret-key" \
#                        --install-dir /opt/capture     \
#                        --service-name capture
#
# Options:
#   --api-secret   <string>   Authentication key for the Capture API  (prompted if omitted; Enter generates one)
#   --port         <int>      Port the server listens on              (default: 59232)
#   --listen       <address>  IP address the server binds to          (default: 0.0.0.0)
#   --install-dir  <path>     Directory to install the binary         (default: /usr/local/bin)
#   --service-name <name>     systemd service name                    (default: capture)

set -euo pipefail

# ---------------------------------------------------------------------------
# Helpers
# ---------------------------------------------------------------------------

step()    { echo -e "\n\033[0;36m==> $*\033[0m"; }
success() { echo -e "    \033[0;32m$*\033[0m"; }
warn()    { echo -e "    \033[0;33mWARNING: $*\033[0m"; }
die()     { echo -e "\n\033[0;31mERROR: $*\033[0m" >&2; exit 1; }

# ---------------------------------------------------------------------------
# Require root
# ---------------------------------------------------------------------------

if [[ $EUID -ne 0 ]]; then
    die "This script must be run as root (sudo)."
fi

# ---------------------------------------------------------------------------
# Defaults
# ---------------------------------------------------------------------------

API_SECRET=""
PORT=59232
LISTEN="0.0.0.0"
INSTALL_DIR="/usr/local/bin"
SERVICE_NAME="capture"

# ---------------------------------------------------------------------------
# Parse arguments
# ---------------------------------------------------------------------------

while [[ $# -gt 0 ]]; do
    case "$1" in
        --api-secret)   API_SECRET="$2";   shift 2 ;;
        --port)         PORT="$2";         shift 2 ;;
        --listen)       LISTEN="$2";       shift 2 ;;
        --install-dir)  INSTALL_DIR="$2";  shift 2 ;;
        --service-name) SERVICE_NAME="$2"; shift 2 ;;
        *) die "Unknown option: $1" ;;
    esac
done

# ---------------------------------------------------------------------------
# Step 1 – Detect architecture
# ---------------------------------------------------------------------------

step "Detecting system architecture"

MACHINE=$(uname -m)
case "$MACHINE" in
    x86_64)         ARCH="amd64" ;;
    aarch64|arm64)  ARCH="arm64" ;;
    *) die "Unsupported architecture: $MACHINE" ;;
esac

success "Architecture: $ARCH"

# ---------------------------------------------------------------------------
# Step 2 – Fetch latest release from GitHub
# ---------------------------------------------------------------------------

step "Fetching latest release information from GitHub"

RELEASE_JSON=$(curl -fsSL \
    -H "Accept: application/vnd.github+json" \
    https://api.github.com/repos/bluewave-labs/capture/releases/latest)

# A here-string, because echo can die of SIGPIPE when grep stops at the first match,
# and pipefail would then end the script.
VERSION=$(grep -m1 '"tag_name"' <<< "$RELEASE_JSON" | cut -d'"' -f4)               # e.g. v1.3.2
VERSION_NUM=${VERSION#v}                                                            # e.g. 1.3.2

success "Latest version: $VERSION"

# ---------------------------------------------------------------------------
# Step 3 – Resolve download URL
# ---------------------------------------------------------------------------

step "Resolving download URL"

ASSET_NAME="capture_${VERSION_NUM}_linux_${ARCH}.tar.gz"
DOWNLOAD_URL=$(echo "$RELEASE_JSON" \
    | grep "browser_download_url" \
    | grep "$ASSET_NAME" \
    | cut -d'"' -f4)

if [[ -z "$DOWNLOAD_URL" ]]; then
    die "Could not find asset '$ASSET_NAME' in the latest release. \
Check https://github.com/bluewave-labs/capture/releases/latest for available assets."
fi

success "Download URL: $DOWNLOAD_URL"

# ---------------------------------------------------------------------------
# Step 4 – Download and extract
# ---------------------------------------------------------------------------

step "Downloading archive"

TMP_DIR=$(mktemp -d)
trap 'rm -rf "$TMP_DIR"' EXIT

ARCHIVE_PATH="$TMP_DIR/$ASSET_NAME"
curl -fsSL --output "$ARCHIVE_PATH" "$DOWNLOAD_URL"
success "Saved to: $ARCHIVE_PATH"

step "Extracting archive"

EXTRACT_DIR="$TMP_DIR/extracted"
mkdir -p "$EXTRACT_DIR"
tar -xzf "$ARCHIVE_PATH" -C "$EXTRACT_DIR"

BINARY_PATH=$(find "$EXTRACT_DIR" -type f -name "capture" | head -n1)
if [[ -z "$BINARY_PATH" ]]; then
    die "capture binary not found in the extracted archive."
fi

success "Binary found: $BINARY_PATH"

# ---------------------------------------------------------------------------
# Step 5 – Install binary
# ---------------------------------------------------------------------------

step "Installing to $INSTALL_DIR"

mkdir -p "$INSTALL_DIR"

# Stop the service before replacing the binary (no-op if not yet installed)
systemctl stop "$SERVICE_NAME" 2>/dev/null || true

INSTALL_PATH="$INSTALL_DIR/capture"
install -m 0755 "$BINARY_PATH" "$INSTALL_PATH"
success "Binary installed: $INSTALL_PATH"

# ---------------------------------------------------------------------------
# Step 6 – Collect configuration
# ---------------------------------------------------------------------------

SERVICE_FILE="/etc/systemd/system/${SERVICE_NAME}.service"
CONFIG_DIR="/etc/capture"
SECRET_FILE="${CONFIG_DIR}/${SERVICE_NAME}.secret"
SECRET_GENERATED=false

step "Configuration"

# On a reinstall or upgrade, keep the secret Checkmate already uses: first from the
# root-only secret file, then from a unit file written by an older installer.
OLD_SECRET_UNREADABLE=false
if [[ -z "$API_SECRET" && -f "$SECRET_FILE" ]]; then
    # A file edited by hand may end in CRLF; $(...) drops only the LF.
    API_SECRET=$(cat "$SECRET_FILE")
    API_SECRET=${API_SECRET%$'\r'}
    [[ -n "$API_SECRET" ]] && success "Keeping the existing API secret from $SECRET_FILE"
fi
if [[ -z "$API_SECRET" && -f "$SERVICE_FILE" ]] && grep -q 'API_SECRET=' "$SERVICE_FILE"; then
    API_SECRET=$(sed -n 's/^Environment="API_SECRET=\(.*\)"$/\1/p' "$SERVICE_FILE")
    if [[ -z "$API_SECRET" ]]; then
        # Hand-edited units quote differently; systemd has already parsed the unit, so ask it.
        API_SECRET=$(systemctl show -p Environment --value "$SERVICE_NAME" 2>/dev/null \
            | xargs -n1 printf '%s\n' 2>/dev/null | sed -n 's/^API_SECRET=//p' | head -n1) || true
    fi
    if [[ -n "$API_SECRET" ]]; then
        success "Keeping the existing API secret from $SERVICE_FILE"
    else
        OLD_SECRET_UNREADABLE=true
    fi
fi

# When the script is piped into bash, stdin is the script itself, so read from the terminal.
if [[ -z "$API_SECRET" ]] && { : </dev/tty; } 2>/dev/null; then
    if [[ "$OLD_SECRET_UNREADABLE" == true ]]; then
        warn "$SERVICE_FILE sets API_SECRET, but it could not be read. Enter the secret Checkmate uses to keep the connection working."
    fi
    read -rsp "Enter API_SECRET, or press Enter to generate a random one: " API_SECRET </dev/tty
    echo
elif [[ -z "$API_SECRET" && "$OLD_SECRET_UNREADABLE" == true ]]; then
    die "$SERVICE_FILE sets API_SECRET, but it could not be read. Run the script again with --api-secret and the secret Checkmate uses."
fi

if [[ -z "$API_SECRET" ]]; then
    API_SECRET=$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')
    SECRET_GENERATED=true
    success "Generated a random API secret."
fi

if [[ "$API_SECRET" == *$'\n'* ]]; then
    die "API_SECRET must not contain a newline."
fi
if (( ${#API_SECRET} < 16 )); then
    warn "API_SECRET is shorter than 16 characters and may be easy to guess."
fi

# Only root can read the secret; Capture reads it through API_SECRET_FILE.
install -d -m 0700 -o root -g root "$CONFIG_DIR"
(umask 077 && printf '%s' "$API_SECRET" > "$SECRET_FILE")
chmod 0600 "$SECRET_FILE"
chown root:root "$SECRET_FILE"
success "API secret stored in $SECRET_FILE (readable by root only)"

# ---------------------------------------------------------------------------
# Step 7 – Create / update systemd service
# ---------------------------------------------------------------------------

step "Writing systemd service unit"

cat > "$SERVICE_FILE" <<EOF
[Unit]
Description=Capture hardware monitoring agent
Documentation=https://github.com/bluewave-labs/capture
After=network.target

[Service]
ExecStart=${INSTALL_PATH}
WorkingDirectory=${INSTALL_DIR}
Restart=always
RestartSec=3
Type=simple
ProtectSystem=strict
ProtectHome=true
NoNewPrivileges=true
RestrictNamespaces=yes
ProtectKernelTunables=yes
ProtectKernelLogs=yes
ProtectControlGroups=yes
Environment="API_SECRET_FILE=${SECRET_FILE}"
Environment="PORT=${PORT}"
Environment="LISTEN=${LISTEN}"
Environment="GIN_MODE=release"

[Install]
WantedBy=multi-user.target
EOF

success "Service unit written: $SERVICE_FILE"

# ---------------------------------------------------------------------------
# Step 8 – Enable and start
# ---------------------------------------------------------------------------

step "Enabling and starting service '$SERVICE_NAME'"

systemctl daemon-reload
systemctl enable "$SERVICE_NAME"
systemctl restart "$SERVICE_NAME"

if systemctl is-active --quiet "$SERVICE_NAME"; then
    success "Service is running."
else
    warn "Service did not start cleanly. Check logs with: journalctl -u $SERVICE_NAME -n 50"
fi

# ---------------------------------------------------------------------------
# Done
# ---------------------------------------------------------------------------

echo ""
echo "================================================="
echo "  Capture $VERSION installed successfully!"
echo "================================================="
echo ""
echo "  Install path  : $INSTALL_PATH"
echo "  Service name  : $SERVICE_NAME"
echo "  Listen address: $LISTEN"
echo "  Port          : $PORT"
echo "  Secret file   : $SECRET_FILE"
echo ""
# Print a generated secret only to a terminal, not into the logs of an unattended run.
if [[ "$SECRET_GENERATED" == true && -t 1 ]]; then
    echo "  API secret (enter this in Checkmate when you add the server):"
    echo "    $API_SECRET"
    echo ""
fi
echo "  Show the API secret later with: sudo cat $SECRET_FILE"
echo ""
echo "  Useful commands:"
echo "    systemctl status  $SERVICE_NAME"
echo "    systemctl stop    $SERVICE_NAME"
echo "    systemctl start   $SERVICE_NAME"
echo "    systemctl restart $SERVICE_NAME"
echo "    journalctl -u     $SERVICE_NAME -f"
echo ""
HEALTH_HOST="$LISTEN"
case "$HEALTH_HOST" in
    ""|0.0.0.0) HEALTH_HOST="127.0.0.1" ;;
    ::) HEALTH_HOST="[::1]" ;;
    *:*) HEALTH_HOST="[$HEALTH_HOST]" ;;
esac
echo "  Health check:"
echo "    curl http://$HEALTH_HOST:$PORT/health"
echo ""
