#!/system/bin/sh
MODDIR="${0%/*}"
DATA_DIR="/data/adb/gh-mcp"
PID_FILE="$DATA_DIR/ghmcp.pid"
LOG_FILE="$DATA_DIR/daemon.log"
STATE_FILE="$DATA_DIR/state.json"
CONF_FILE="$DATA_DIR/config.env"

mkdir -p "$DATA_DIR/tsnet-state" "$DATA_DIR/home"

load_conf() {
  GH_TOKEN=""
  MCP_SECRET=""
  TS_HOSTNAME="gh-mcp"
  TS_AUTHKEY=""
  AUTO_START="1"
  [ -f "$CONF_FILE" ] && . "$CONF_FILE"
  if [ -z "$MCP_SECRET" ]; then
    MCP_SECRET="$(cat /proc/sys/kernel/random/uuid 2>/dev/null | tr -d '-' | cut -c1-24)"
    [ -z "$MCP_SECRET" ] && MCP_SECRET="ghmcp$(date +%s)secret"
  fi
}

is_running() {
  [ -f "$PID_FILE" ] || return 1
  pid="$(cat "$PID_FILE" 2>/dev/null)"
  [ -n "$pid" ] && [ -d "/proc/$pid" ] && grep -q "ghmcp" "/proc/$pid/cmdline" 2>/dev/null
}

write_stopped_state() {
  ver="$("$MODDIR/bin/ghmcp" version 2>/dev/null || echo unknown)"
  cat > "$STATE_FILE.tmp" <<EOF
{
  "phase": "stopped",
  "status": "Stopped",
  "version": "$ver",
  "pid": 0,
  "hostname": "${TS_HOSTNAME:-gh-mcp}",
  "updated_at": $(date +%s)
}
EOF
  mv -f "$STATE_FILE.tmp" "$STATE_FILE"
}

cmd_start() {
  load_conf
  if is_running; then
    echo "already running (pid $(cat "$PID_FILE"))"
    return 0
  fi

  # Keep log bounded (~256KB)
  if [ -f "$LOG_FILE" ]; then
    sz="$(wc -c < "$LOG_FILE" 2>/dev/null || echo 0)"
    if [ "$sz" -gt 262144 ]; then
      tail -n 300 "$LOG_FILE" > "$LOG_FILE.tmp" && mv -f "$LOG_FILE.tmp" "$LOG_FILE"
    fi
  fi

  export DATA_DIR="$DATA_DIR"
  export TS_STATE_DIR="$DATA_DIR/tsnet-state"
  export APP_HOME_DIR="$DATA_DIR/home"
  export STATE_FILE="$STATE_FILE"
  export GH_BIN="$MODDIR/bin/gh"
  export GH_TOKEN="$GH_TOKEN"
  export MCP_SECRET="$MCP_SECRET"
  export TS_HOSTNAME="${TS_HOSTNAME:-gh-mcp}"
  export TS_AUTHKEY="$TS_AUTHKEY"

  echo "[ctl] $(date '+%Y-%m-%d %H:%M:%S') starting ghmcp" >> "$LOG_FILE"
  nohup "$MODDIR/bin/ghmcp" </dev/null >>"$LOG_FILE" 2>&1 &
  pid=$!
  echo "$pid" > "$PID_FILE"
  echo -900 > "/proc/$pid/oom_score_adj" 2>/dev/null || true
  echo "started (pid $pid)"
}

cmd_stop() {
  load_conf
  if is_running; then
    pid="$(cat "$PID_FILE")"
    kill "$pid" 2>/dev/null || true
    i=0
    while [ "$i" -lt 15 ] && [ -d "/proc/$pid" ]; do
      sleep 0.2
      i=$((i + 1))
    done
    [ -d "/proc/$pid" ] && kill -9 "$pid" 2>/dev/null || true
  fi
  rm -f "$PID_FILE"
  write_stopped_state
  echo "stopped"
}

cmd_status() {
  load_conf
  ver="$(grep '^version=' "$MODDIR/module.prop" 2>/dev/null | cut -d= -f2-)"
  [ -z "$ver" ] && ver="$("$MODDIR/bin/ghmcp" version 2>/dev/null || echo unknown)"
  if is_running; then
    running="true"
    pid="$(cat "$PID_FILE")"
  else
    running="false"
    pid="0"
  fi
  state="{}"
  [ -f "$STATE_FILE" ] && state="$(cat "$STATE_FILE")"
  printf '{"running":%s,"pid":%s,"module_version":"%s","state":%s}\n' "$running" "$pid" "$ver" "$state"
}

cmd_get_config() {
  load_conf
  esc() {
    printf '%s' "$1" | sed 's/\\/\\\\/g; s/"/\\"/g'
  }
  printf '{"gh_token":"%s","mcp_secret":"%s","ts_hostname":"%s","ts_authkey":"%s","auto_start":%s}\n' \
    "$(esc "$GH_TOKEN")" \
    "$(esc "$MCP_SECRET")" \
    "$(esc "$TS_HOSTNAME")" \
    "$(esc "$TS_AUTHKEY")" \
    "$( [ "$AUTO_START" = "1" ] && echo true || echo false )"
}

cmd_save_config_b64() {
  b64="$1"
  [ -z "$b64" ] && { echo "missing payload" >&2; exit 1; }
  printf '%s' "$b64" | base64 -d > "$CONF_FILE.tmp"
  chmod 600 "$CONF_FILE.tmp"
  mv -f "$CONF_FILE.tmp" "$CONF_FILE"
  echo "saved"
}

cmd_check_update() {
  load_conf
  export GH_TOKEN="$GH_TOKEN"
  "$MODDIR/bin/ghmcp" check-update
}

cmd_update() {
  load_conf
  export MODDIR="$MODDIR"
  export DATA_DIR="$DATA_DIR"
  export GH_TOKEN="$GH_TOKEN"
  out="$("$MODDIR/bin/ghmcp" self-update)"
  rc=$?
  if [ "$rc" -ne 0 ]; then
    echo "$out"
    return "$rc"
  fi
  # Restart using the newly swapped ctl.sh and binary!
  sh "$MODDIR/ctl.sh" restart >/dev/null 2>&1
  echo "$out"
}

case "${1:-}" in
  start) cmd_start ;;
  stop) cmd_stop ;;
  restart) cmd_stop; cmd_start ;;
  status) cmd_status ;;
  get-config) cmd_get_config ;;
  save-config-b64) cmd_save_config_b64 "$2" ;;
  logs) tail -n "${2:-150}" "$LOG_FILE" 2>/dev/null || true ;;
  clear-logs) : > "$LOG_FILE"; echo "cleared" ;;
  check-update) cmd_check_update ;;
  update) cmd_update ;;
  *) echo "usage: ctl.sh {start|stop|restart|status|get-config|save-config-b64|logs|clear-logs|check-update|update}" >&2; exit 2 ;;
esac
