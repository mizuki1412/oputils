#! /bin/sh

SERVICE_NAME=waster
SERVICE=/data/oputils/oputils

#启动方法 
start(){
  count=`ps -ef |grep -e "$SERVICE" |grep -v "grep" |wc -l`
  if [ $count -eq 0 ];then
    echo "Starting $SERVICE_NAME ..."
    # 这里mem计算mb，一般超过45%就行，top中带小数点的值就是mb  --cpu=23 --mem=2550
    $SERVICE waster &
  fi
  echo "$SERVICE_NAME started ..."
}

#停止方法    
stop(){    
  ps -ef |grep -e "$SERVICE" |grep -v "grep" |awk '{print $2}'|xargs kill -9
}

# 检查是否运行中
active(){
  start
}

    
case "$1" in
  active)
  active
  ;;
  start)
  start
  ;;
  stop)
  stop
  ;;
  restart)
  stop
  start
  ;;
*)    
printf 'Usage: %s {start|stop|restart}\n' "$prog"    
exit 1    
;;    
esac  

