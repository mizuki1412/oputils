#! /bin/sh

# oputils 服务管理脚本
# 用法：
#   ./app.sh start upload-server --path /data/uploads --port 18080
#   ./app.sh stop
#   ./app.sh restart upload-server --path /data/uploads --port 18080
#   ./app.sh active
# start/restart 后面的所有参数，原样传给 oputils 二进制
# sh app.sh start upload-server --path ./89 --port 9090

SERVICE_NAME=oputils
SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)
BIN=$SCRIPT_DIR/oputils
PID_FILE=/var/run/$SERVICE_NAME.pid
LOG_FILE=$SCRIPT_DIR/app.log

start(){
  if [ ! -x "$BIN" ]; then
    echo "binary not found: $BIN"
    exit 1
  fi
  if [ $# -eq 0 ]; then
    echo "Usage: $0 start <oputils子命令及参数...>"
    echo "e.g.  $0 start upload-server --path /data/uploads --port 18080"
    exit 1
  fi
  if [ -f "$PID_FILE" ] && kill -0 $(cat "$PID_FILE") 2>/dev/null; then
    echo "$SERVICE_NAME already running (pid $(cat "$PID_FILE"))"
    return
  fi
  echo "Starting $SERVICE_NAME: $BIN $@ ..."
  nohup "$BIN" "$@" > "$LOG_FILE" 2>&1 &
  echo $! > "$PID_FILE"
  echo "$SERVICE_NAME started (pid $(cat "$PID_FILE")) log: $LOG_FILE"
}

stop(){
  if [ ! -f "$PID_FILE" ] || ! kill -0 $(cat "$PID_FILE") 2>/dev/null; then
    echo "$SERVICE_NAME not running"
    rm -f "$PID_FILE"
    return
  fi
  echo "Stopping $SERVICE_NAME ..."
  kill $(cat "$PID_FILE")
  rm -f "$PID_FILE"
  echo "$SERVICE_NAME stopped"
}

active(){
  if [ -f "$PID_FILE" ] && kill -0 $(cat "$PID_FILE") 2>/dev/null; then
    echo "$SERVICE_NAME is running (pid $(cat "$PID_FILE"))"
  else
    echo "$SERVICE_NAME is not running"
  fi
}

ACTION=$1
if [ "$#" -gt 0 ]; then
  shift
fi

case "$ACTION" in
  start)
    start "$@"
    ;;
  stop)
    stop
    ;;
  restart)
    stop
    start "$@"
    ;;
  active)
    active
    ;;
  *)
    echo "Usage: $0 {start|stop|restart|active} [oputils子命令及参数...]"
    exit 1
    ;;
esac
