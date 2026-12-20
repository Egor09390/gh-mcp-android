#!/system/bin/sh
MODDIR="${0%/*}"
DATA_DIR="/data/adb/gh-mcp"
CONF_FILE="$DATA_DIR/config.env"

# Wait for boot completion (max 60s)
i=0
while [ "$(getprop sys.boot_completed)" != "1" ] && [ "$i" -lt 30 ]; do
  sleep 2
  i=$((i + 1))
done
sleep 5

AUTO_START="1"
[ -f "$CONF_FILE" ] && . "$CONF_FILE"

if [ "$AUTO_START" = "1" ]; then
  sh "$MODDIR/ctl.sh" start
fi
