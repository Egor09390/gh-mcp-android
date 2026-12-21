#!/system/bin/sh
MODDIR="${0%/*}"
echo "=== GH MCP Restart ==="
sh "$MODDIR/ctl.sh" restart
sleep 1
sh "$MODDIR/ctl.sh" status
