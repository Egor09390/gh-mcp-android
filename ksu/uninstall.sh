#!/system/bin/sh
MODDIR="${0%/*}"
sh "$MODDIR/ctl.sh" stop >/dev/null 2>&1 || true
