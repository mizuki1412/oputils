# oputils

运维工具

# cmd: tcp-con

检查端口是否连通 30s超时

# cmd: waster

消耗cpu、内存、存储。

原理上就是简单的对一块大数组进行反复的赋值，达到消耗cpu和内存的目的。

run `./waster -h` for help

不传 `--cpu`/`--mem` 时自动增压：内存补量至 62% 以上（每 2 分钟校准一次；可用内存低于总内存的 5% 时释放占用），cpu 每核按需忙闲、每分钟校准，保持在 50% 以上。

```shell
## 自动增压（默认，无需参数）
./waster

## 固定参数：占用 5% cpu、增加 256MB 内存
./waster --cpu=5 --mem=256

## 占用20%的总内存，占用一核cpu
./waster --mem=20

## 占用2核
./waster --core=2

## 生成20GB的文件 /demo/test.bin， 生成完后，将执行内存和cpu占用
./waster --mem=2 --spath=/demo/test.bin --ssize=20
```

# cmd: code-line

统计目录下的代码行数，跳过空行和纯注释行，跳过 `node_modules`、产物目录（`dist`/`build`/`target`/`out`/`bin`/`obj`/`coverage`）和隐藏目录/文件（`.git`、`.idea` 等），只统计常见源码后缀。

```shell
## 统计当前目录
./oputils code-line

## 统计指定目录
./oputils code-line -p ./cmd
```

# cmd: xc-check

在 linux 服务器上汇总监听端口：执行 `netstat -lntpu`，按程序归类 pid、监听端口，并通过 `/proc/<pid>/exe`、`/proc/<pid>/cwd` 列出执行文件与工作目录（等价于 `ll /proc/<pid>/exe`）。

```shell
## 需要 root 才能看到全部进程的 pid 与 /proc 信息
sudo ./oputils xc-check
```

结果写入当前目录的 `xc-report.md`（按程序归类，含 pid、exe、cwd 与监听端口）。

# cmd: upload-server

启动文件接收服务（gin），提供 `POST /upload` 接口，接收任意文件，以multipart表单的 `file` 字段上传（curl 也可直接使用）。服务端流式落盘：数据从网络直接写入目标文件，单次写盘、无临时文件，支持超大文件（如几十GB）。

```shell
## 存放目录为 /data/uploads（不存在会自动创建），监听 18080
./waster upload-server --path /data/uploads --port 9090

## curl 直接上传
curl -X POST http://127.0.0.1:18080/upload -F "file=@demo.sql"
```

同名文件会被覆盖（scp 语义）；文件名会做安全处理，只保留文件名本身，防路径穿越。

# cmd: upload-client

命令行上传文件，支持通配符（可多个），目标为 nginx 或 upload-server 的地址。流式传输，大文件不占内存。

```shell
## 上传当前目录所有 .sql 到 nginx，nginx 转发给 upload-server
./oputils upload-client './*.sql' --url http://10.25.28.216:8000/upload

## 多个通配符一起传
./waster upload-client './a/*.sql' './b/*.csv' --url http://192.168.1.10:8080/upload
```

经 nginx 转发时，nginx 需要配置 `client_max_body_size`（默认 1MB，大文件会 413），建议同时开启 `proxy_request_buffering off`，参考 `mod_uploader/nginx_upload.conf`。