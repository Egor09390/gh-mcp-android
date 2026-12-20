#!/system/bin/sh
MODDIR="${0%/*}"
echo "=== GH MCP Hot-Update / Restart ==="
echo "Checking latest GitHub Release..."
res="$(sh "$MODDIR/ctl.sh" check-update 2>/dev/null)"
echo "$res"
if echo "$res" | grep -q '"has_update":true'; then
  echo "New version found! Applying live hot-update (no reboot)..."
  sh "$MODDIR/ctl.sh" update
  echo "Done! Daemon restarted on new version."
elif echo "$res" | grep -q '"error":'; then
  echo "Update check failed. Restarting daemon..."
  sh "$MODDIR/ctl.sh" restart
else
  echo "Already up to date. Restarting daemon..."
  sh "$MODDIR/ctl.sh" restart
fi
sleep 1
sh "$MODDIR/ctl.sh" status
