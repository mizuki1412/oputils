# oputils（Go 运维工具集，单二进制 + cobra 子命令，主要跑在 Linux）

## 常用命令

- 构建 Linux 产物（Windows 上直接执行，CGO=0，内嵌 tzdata）：`.\build.bat` → `build/oputils`（linux/**arm64**；脚本里 `GOARCH=arm64`，Windows exe 构建行已注释掉）
- 只构建当前平台（Windows exe）：`go build -o build/oputils.exe .`
- 手动构建 Linux amd64：

  ```powershell
  $env:CGO_ENABLED="0"; $env:GOOS="linux"; $env:GOARCH="amd64"
  go build -tags timetzdata -trimpath -ldflags="-s -w" -o build/oputils .
  ```

- 测试：`go test ./...`（单包 `go test ./mod_waster -v`）
- 静态检查：`go vet ./...`
- 格式化：只对改动的文件 `gofmt -w <file>`；本仓库 checkout 是 CRLF，`gofmt -l .` 会把所有 CRLF 文件都报出来，不能当门禁
- 本地运行：`go run . <子命令> ...`，如 `go run . code-line -p ./cmd`
- 部署：`build/app.sh start <子命令及参数...>`（nohup + pid 文件 + app.log），支持 `stop`/`restart`/`active`；`build/waster.sh` 是旧的 waster 专用脚本

## 架构

- 入口 `main.go`：用 go-frame `pkg/cli` 的 `RootCMD` → `AddChildCMD` → `Execute` 注册命令。
- 当前注册 7 个命令：`waster`、`upload-server`、`upload-client`、`code-line`、`sys-scan`（原 `xc-check` 更名并重写）、`agent`、`mock-center`。
- 新增子命令：在 `cmd/` 写 `XxxCmd() *cobra.Command`（声明 flag，Run 里调业务），再在 `main.go` 加一行 `cli.AddChildCMD(cmd.XxxCmd())`。
- `cmd/` 只做 CLI 壳，业务在 `mod_*`：
  - `mod_waster/`：消耗 CPU/内存/磁盘。不传 `--cpu`/`--mem` 时自动增压（内存 ≥62%、CPU ≥50%，周期自校准）；按宿主机 `/proc` 统计，无 cgroup 适配。另从 yml 的 `waster.db.conns` 读取多个数据库连接（mysql/postgres），启动时建库 `oputils`/20 张表/10 万行，之后每随机 5-10 分钟读写一次（`mod_waster/db.go`）。
  - `mod_uploader/`：gin 流式上传服务（`POST /upload`）与流式上传客户端；nginx 反向代理样例在同目录 `nginx_upload.conf`。
  - `mod_sys_scan/`：`sys-scan` 系统扫描（Linux/Windows）：监听业务程序与端口（netstat，Linux 无 netstat 时回退 `/proc/net`）、系统信息、定时任务、开机启动项、nginx/java/tomcat/redis/mysql/postgres/mongo 资源与配置端点分析（含 JAR 拆包、存活 TCP 连接印证）、Linux Docker 容器配置（`docker ps` + `docker inspect` 还原容器配置/端口/挂载/环境变量/Compose 信息，Windows 不采集）、Markdown 报告与按报告“打包资源清单”打 tar.gz。OS 采集用 `scan_linux.go`/`scan_windows.go`、`docker_linux.go`/`docker_windows.go` 构建标签隔离，解析/分析/打包为公共代码便于单测。
  - `mod_agent/`：`agent` 运维终端代理（wss 主动外连中心，收签名 `cmd`/`plan.update`、动作注册表与本地白名单 `deny_actions`/`allowed_writes`、巡检调度与结果缓存上报、本地 `audit.jsonl`）与 `mock-center` 本地 mock 中心（wss 接入、签名指令/计划下发、`/mock/*` HTTP 联调接口）。协议见 `mod_agent/protocol.schema.json`；WebSocket 库 gorilla/websocket 只在本包使用；`scan.sys` 的 sys-scan 能力由 `cmd/agent.go` 注入避免 `mod_*` 互引。文件传输走同一条连接的二进制帧（`fileproto.go` 定帧格式与签名，`transfer.go` 收发状态机，`fileactions.go` 的 `file.list`/`file.pull`/`file.push` 动作），路径受 `file_roots` 与 `allowed_writes.paths` 双重约束。
  - `cmd/code_line.go`：自包含工具（代码行统计）。
- `common/` 是跨子命令的运维能力层，依赖方向为 `cmd → mod_* → common/* → go-frame/标准库/第三方库`，`common` 不得反向 import `cmd`/`mod_*`：
  - `common/platform`：平台适配（root/管理员判断、当前用户、Linux uid→用户名、Windows 控制台输出解码、PowerShell 执行、Toolhelp 进程名快照）。
  - `common/sysinfo`：主机信息采集、实时内存/CPU 读取与 `ProcessList` 进程摘要（封装 gopsutil/v4，供 sys-scan 报告、waster 增压循环与 agent 共用）。
  - `common/netutil`：netstat/`/proc/net` 的监听端口与连接解析、地址/端口/主机校验、IP 规范化、`ListenPort`/`RemoteConn` 类型。
  - `common/fileutil`：文件名安全、路径包含判断、文件/目录判断、按行拆分。
  - `common/filepack`：tar.gz 归档打包（`Pack` 落文件、`WriteTarGz` 流式写入），供 sys-scan“打包资源清单”与 agent 目录下载共用。
  - `common/dbutil`：数据库连接配置与校验、MySQL/Postgres DSN、标识符引用与占位符、`Ping` 只读探活（`mod_waster` 的 `DBConn` 是 `dbutil.Conn` 别名）。
  - `common/format`：字节数、百分比、运行时长格式化。
- 测试位置：`common/netutil/netstat_test.go`（netstat/proc 解析与地址校验）、`common/dbutil/dbutil_test.go`（连接校验与 DSN）、`common/sysinfo/process_test.go`（进程列表）、`common/filepack/filepack_test.go`（归档打包）、`mod_sys_scan/*_test.go`（cron/systemd、配置端点提取与脱敏、nginx/java 分析、docker inspect 解析/容器资源/脱敏、报告与打包）、`mod_waster/waster_test.go`（增压目标计算）、`mod_waster/db_test.go`（数据库配置解析）、`mod_agent/*_test.go`（签名验签/防重放、本地策略、检查项、调度持久化、协议 schema、文件传输帧与收发端到端联调、agent+mock 中心端到端联调）。
- flag 读取链路：Cobra flag → go-frame 在 Run 前 `viper.BindPFlags` → `configkit.GetString/GetInt("同名flag")`。名字必须一致，默认值也常在 cmd 和 mod 各写一遍：

  ```go
  // cmd/upload_server.go
  uploadServerCmd.Flags().String("port", "18080", "监听端口")
  // mod_uploader/server.go
  port := configkit.GetString("port", "18080")
  ```

  `cmd/code_line.go` 直接用 `cmd.Flags().GetString("path")`，属现状例外。
- go-frame 还会自动加载当前目录下的 `config.yaml`（存在时），也可用 `-c /path/xxx.yml` 指定；取值优先级 flag > 环境变量 > config > 默认值。

## 约定与边界

- 代码要同时能编译 Windows 和 Linux（服务器运行 Linux）；不要引入只有单平台能编译的依赖/系统调用。`sys-scan` 的 Linux 采集依赖 `/proc`、`netstat`、systemd/cron 文件与 `docker` CLI（`docker ps`/`docker inspect`），Windows 采集依赖 `netstat -ano`、PowerShell、`reg query`，均按 OS 构建标签隔离或仅在运行时调用；Windows 明确不采集 Docker。
- 通用能力先放 `common/` 对应子包，`mod_*` 只保留业务编排，且 `mod_*` 之间不互相 import；平台差异用 `_linux.go`/`_windows.go` 构建标签隔离。第三方库尽量收敛到 common（如 gopsutil 只在 `common/sysinfo` 使用，gin 只在 `mod_uploader` 使用）。
- 大文件路径必须保持流式：客户端用 `io.Pipe` + multipart，服务端用 `MultipartReader` 直写磁盘；不要改成 `io.ReadAll` 或临时文件中转。
- 日志、注释、用户可见文案用中文；只写解释“为什么”的短注释。
- 日志统一用 go-frame 的 `logkit`，不要引标准库 `log`；`logkit.Info` 等的 `args` 是 slog 键值对，多参数先用 `fmt.Sprintf` 拼成单条 msg 再传（写文件需配 `logger.path`）。
- 已知限制用 `// shortcut: <限制>, <何时升级>` 标记（现有示例在 `cmd/code_line.go`、`mod_sys_scan/`）。
- 命令、flag、行为变化同步更新 `README.md`（用户文档）。
- go-frame 固定用已发布版本 `github.com/mizuki1412/go-frame v1.1.1`；要改框架请发新版本再升级，不要恢复本地 `go.work`。
- `go.mod` 声明 Go 1.27.0，用旧工具链会构建失败。

## 完成前验证

1. `go vet ./...` 通过
2. `go test ./...` 全部通过
3. 改动过的 `.go` 文件 `gofmt -w` 后无 diff
4. 涉及构建/依赖的改动，再跑一次 `.\build.bat` 确认 `build/oputils` 生成成功，并用 `go build -o build/oputils.exe .` 确认 Windows 也能编译

## 陷阱

- `go.work` / `go.work.sum` 已被删除且在 `.gitignore` 里；不要重建指向本地 go-frame 的 workspace，否则会绕过 v1.1.1。
- `cmd/tcp_con.go`（`TcpConCmd`）和 `cmd/test0.go`（`Test`）没有在 `main.go` 注册，是遗留/未接线代码；改了也不会出现在二进制里。
- `cmd/test0.go` 硬编码 `D:/ycj/doris-data`，属于临时脚本，不要当生产功能。
- `waster` 自动增压只在 `--cpu` 和 `--mem` 都不传时启用；只传一个，另一个不会自动补。`--mem` 单位是 MB。README 里的 `--core` 示例是过时的（没有这个 flag）。
- `waster` 按宿主机 `/proc/meminfo`、`/proc/stat` 计算，容器里会越过 cgroup 限额（内存可能被 OOM kill、CPU 可能打满配额），容器场景不要直接用。
- `build/oputils`、`build/oputils.exe`、`build/waster`、`build/config.yaml` 是构建产物/本地配置（已 gitignore，config.yaml 不再跟踪）；`build/app.sh`、`build/waster.sh` 是跟踪的脚本。
- 仓库在 Windows 下 checkout 为 CRLF，gofmt 认为 CRLF 文件未格式化，这是行尾差异不是代码问题。

## 详细文档

- 用户使用说明：`README.md`
- 数据库保活配置示例：`config.example.yaml`
- nginx 上传配置样例：`mod_uploader/nginx_upload.conf`
