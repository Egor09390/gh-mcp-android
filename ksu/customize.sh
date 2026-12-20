#!/system/bin/sh
SKIPUNZIP=0

if [ "$ARCH" != "arm64" ]; then
  abort "! Only arm64 devices are supported (detected: $ARCH)"
fi

ui_print "- Installing GH MCP Server (KernelSU Module, zero APK)"

set_perm_recursive "$MODPATH" 0 0 0755 0644
set_perm "$MODPATH/bin/ghmcp" 0 0 0755
set_perm "$MODPATH/bin/gh" 0 0 0755
set_perm "$MODPATH/ctl.sh" 0 0 0755
set_perm "$MODPATH/service.sh" 0 0 0755
set_perm "$MODPATH/action.sh" 0 0 0755
set_perm "$MODPATH/uninstall.sh" 0 0 0755

DATA_DIR="/data/adb/gh-mcp"
mkdir -p "$DATA_DIR/tsnet-state" "$DATA_DIR/home"
chmod 700 "$DATA_DIR"

if [ ! -f "$DATA_DIR/config.env" ]; then
  SECRET="$(cat /proc/sys/kernel/random/uuid 2>/dev/null | tr -d '-' | cut -c1-24)"
  [ -z "$SECRET" ] && SECRET="ghmcp$(date +%s)secret"
  cat > "$DATA_DIR/config.env" <<EOF
GH_TOKEN=''
MCP_SECRET='$SECRET'
TS_HOSTNAME='gh-mcp'
TS_AUTHKEY=''
AUTO_START='1'
EOF
  chmod 600 "$DATA_DIR/config.env"
  ui_print "- Initialized persistent config in $DATA_DIR/config.env"
else
  ui_print "- Preserved existing config & Tailscale state in $DATA_DIR"
fi

ui_print "- Done! Open WebUI in KSU Manager to configure & start."
ui_print "- Future updates install live from WebUI (~3s, no reboot needed)."
