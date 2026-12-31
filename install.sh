#!/usr/bin/env bash
set -e

# Determine if sudo is required
SUDO=""
if [ "$EUID" -ne 0 ]; then
    if command -v sudo >/dev/null 2>&1; then
        SUDO="sudo"
    else
        echo "Error: This script requires root privileges. Please run as root or install sudo." >&2
        exit 1
    fi
fi

# Configuration variables
REPO="bembudo/health-analytics"  # Change to your GitHub repo
SERVICE_NAME="health-analytics"
SERVICE_FILE="/etc/systemd/system/${SERVICE_NAME}.service"
DROP_IN_FILE="/etc/systemd/system/${SERVICE_NAME}.service.d/override.conf"
ENV_FILE="/etc/health-analytics.env"

# Reuse the directory of an existing install unless INSTALL_DIR is set
EXISTING_DIR=""
if [ -f "$SERVICE_FILE" ]; then
    EXISTING_DIR=$(sed -n 's|^ExecStart=\(.*\)/health-analytics-daemon.*|\1|p' "$SERVICE_FILE" | head -1)
fi
INSTALL_DIR="${INSTALL_DIR:-${EXISTING_DIR:-/opt/health-analytics}}"

echo "=== Installing Health Analytics Daemon ==="

# 1. Detect Architecture
ARCH=$(uname -m)
case "$ARCH" in
    x86_64)
        BINARY_NAME="health-analytics-linux-amd64"
        ;;
    aarch64|arm64)
        BINARY_NAME="health-analytics-linux-arm64"
        ;;
    armv7l)
        BINARY_NAME="health-analytics-linux-armv7"
        ;;
    *)
        echo "Error: Unsupported architecture ($ARCH)"
        exit 1
        ;;
esac

# Download to a staging file, then rename it into place so a running daemon is not overwritten in place
fetch() {
    local url="$1" destination="$2" mode="$3" staged
    staged=$(mktemp)
    if ! curl -fL -o "$staged" "$url"; then
        rm -f "$staged"
        echo "Error: failed to download $url" >&2
        exit 1
    fi
    $SUDO install -m "$mode" "$staged" "${destination}.new"
    $SUDO mv -f "${destination}.new" "$destination"
    rm -f "$staged"
}

# 2. Create Application Directory
echo "Creating installation directory at $INSTALL_DIR..."
$SUDO mkdir -p "$INSTALL_DIR"

# 3. Download Binary from GitHub Releases
DOWNLOAD_URL="https://github.com/${REPO}/releases/latest/download/${BINARY_NAME}"
echo "Downloading $BINARY_NAME from GitHub Releases..."
fetch "$DOWNLOAD_URL" "${INSTALL_DIR}/health-analytics-daemon" 755

# 4. Install Default Config if it doesn't exist
if [ ! -f "${INSTALL_DIR}/config.yaml" ]; then
    echo "Downloading default config.yaml..."
    CONFIG_URL="https://raw.githubusercontent.com/${REPO}/main/config.yaml"
    fetch "$CONFIG_URL" "${INSTALL_DIR}/config.yaml" 644
else
    echo "Existing config.yaml found. Preserving your configuration."
fi

# 5. Create Systemd Service File
echo "Configuring systemd service..."
$SUDO tee "$SERVICE_FILE" > /dev/null <<EOF
[Unit]
Description=Lightweight HTTP Heartbeat Healthchecks Daemon
After=network.target

[Service]
Type=simple
User=root
WorkingDirectory=$INSTALL_DIR
ExecStart=$INSTALL_DIR/health-analytics-daemon
Restart=always
RestartSec=5s

[Install]
WantedBy=multi-user.target
EOF

key_in_file() {
    $SUDO grep -qsE 'HEALTH_ANALYTICS_SECRET_KEY=[^"[:space:]]' "$1" && ! $SUDO grep -qs 'paste-your-key-here' "$1"
}

key_configured() {
    if key_in_file "$ENV_FILE" && $SUDO grep -qs "^EnvironmentFile=$ENV_FILE" "$DROP_IN_FILE"; then
        return 0
    fi
    key_in_file "$DROP_IN_FILE"
}

link_env_file() {
    $SUDO mkdir -p "$(dirname "$DROP_IN_FILE")"
    if [ -f "$DROP_IN_FILE" ]; then
        $SUDO cp -f "$DROP_IN_FILE" "${DROP_IN_FILE}.bak"
        echo "Backed up existing drop-in to ${DROP_IN_FILE}.bak"
    fi
    printf '[Service]\nEnvironmentFile=%s\n' "$ENV_FILE" | $SUDO tee "$DROP_IN_FILE" > /dev/null
}

ensure_secret_key() {
    if key_configured; then
        return 0
    fi
    if key_in_file "$ENV_FILE"; then
        echo "Existing key found in $ENV_FILE. Linking it to the service."
        link_env_file
        return 0
    fi

    local database_name database_path key
    database_name=$(sed -n 's/^database:[[:space:]]*"\{0,1\}\([^"]*\)"\{0,1\}.*/\1/p' "${INSTALL_DIR}/config.yaml" 2>/dev/null | head -1)
    case "$database_name" in
        /*) database_path="$database_name" ;;
        "") database_path="${INSTALL_DIR}/health-analytics.db" ;;
        *) database_path="${INSTALL_DIR}/${database_name}" ;;
    esac
    if [ -f "$database_path" ]; then
        echo "Error: $database_path already exists but no secret key is configured." >&2
        echo "A new key cannot read the SMTP password and OpenRouter key saved in that database." >&2
        echo "Restore the original key in $ENV_FILE, or move the database aside to start fresh." >&2
        return 1
    fi

    if ! command -v openssl >/dev/null 2>&1; then
        echo "Error: openssl is required to generate the secret key. Install it (for example: sudo apt install openssl) and rerun this script." >&2
        return 1
    fi

    key=$(openssl rand -base64 32)
    (umask 077; printf 'HEALTH_ANALYTICS_SECRET_KEY=%s\n' "$key" | $SUDO tee "$ENV_FILE" > /dev/null)
    $SUDO chmod 600 "$ENV_FILE"
    link_env_file

    echo "Generated a new secret key and saved it to $ENV_FILE (readable by root only)."
    echo ""
    echo "Save this key somewhere safe outside this server, such as a password manager:"
    echo "  $key"
    echo "If it is lost, the encrypted SMTP password and OpenRouter key cannot be recovered and must be entered again."
    echo ""
}

# 6. Enable and Start Service (if systemd is available)
if command -v systemctl >/dev/null 2>&1 && systemctl list-units --type=target --all | grep -q basic.target; then
    ensure_secret_key
    $SUDO systemctl daemon-reload
    if key_configured; then
        echo "Enabling and starting systemd service..."
        $SUDO systemctl enable "$SERVICE_NAME"
        $SUDO systemctl restart "$SERVICE_NAME"
        echo "=== Installation Complete! ==="
        echo "Check service status with: sudo systemctl status $SERVICE_NAME"
    else
        echo "=== Installation Complete (Service Not Started) ==="
        echo "Warning: HEALTH_ANALYTICS_SECRET_KEY is not configured in $ENV_FILE or $DROP_IN_FILE."
        echo "The daemon exits without this key. Resolve the message above, then run:"
        echo "  sudo systemctl enable --now $SERVICE_NAME"
    fi
else
    echo "=== Installation Complete (Files & Config Installed)! ==="
    echo "Note: systemd is not active in this environment (e.g., Docker container), so the service was not started automatically."
fi
