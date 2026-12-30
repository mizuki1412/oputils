# oputils

运维工具

## 日志配置（通用）

各命令日志统一使用 go-frame 的 `logkit`（控制台为 slog 文本格式）。配置文件默认读取**进程当前工作目录**下的 `config.yaml`，也可用 `-c /path/xxx.yml` 指定。在 `logger` 节点下配置日志文件与级别：

```yaml
logger:
  path: /data/logs      # 日志目录，配置后才开启文件日志（相对路径按进程工作目录解析）
  name: oputils         # 文件名（无后缀），默认 main，即写入 <path>/<name>.log
  console: true         # 是否同时输出到控制台/stderr，默认 true；false 则只写文件
  level: info           # debug / info / warn / error，默认 info
  max-size: 20          # 单文件最大 MB，默认 20
  max-backups: 5        # 最大保留备份数，默认 0（不限制）
  max-remain: 30        # 最大保留天数，默认 0（不限制）
```

注意：使用 `build/app.sh` 启动时，`app.sh` 会把 stdout/stderr 重定向到脚本目录的 `app.log`。`logger.console` 为 `true`（默认）时日志仍会同时出现在 `app.log` 中；设为 `false` 则只写入 `logger.path` 指定的文件。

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

### 数据库保活（可选）

在 yml 中配置 `waster.db` 后，为每个数据库连接启动独立协程：

1. 启动时检查测试库（默认 `oputils`）是否存在，不存在自动创建（MySQL 使用 `CREATE DATABASE IF NOT EXISTS`，PostgreSQL 先查 `pg_database` 再建库）；
2. 检查并创建 `waster_01` ~ `waster_20` 共 20 张表（默认），缺失的表和数据会自动补齐；
3. 每张表灌入约 5000 行模拟数据，20 张表合计约 10 万行；
4. 之后每隔随机 5-10 分钟，对随机一张表做一次读写（插入 1-5 行、随机更新 1-3 行、清理多出的旧行，并统计行数、查询几行），使总行数长期保持在 10 万左右，模拟数据库持续被使用。

配置文件默认读取运行目录下的 `config.yaml`，也可用 `-c /path/xxx.yml` 指定。`driver` 支持 `mysql` 与 `postgres`，`conns` 可配置任意多个连接，每个连接可单独用 `database` 覆盖顶层测试库名；未配置 `waster.db.conns` 时不启用数据库读写（完整示例见 `config.example.yaml`）：

```yaml
waster:
  db:
    enabled: true          # 设为 false 可整体关闭
    database: oputils      # 测试库名，默认 oputils
    tableCount: 20         # 表数量，默认 20
    totalRows: 100000      # 初始总行数，默认 100000
    intervalMin: 5         # 随机读写间隔下限/分钟，默认 5
    intervalMax: 10        # 随机读写间隔上限/分钟，默认 10
    conns:
      - name: mysql-test
        driver: mysql
        host: 127.0.0.1
        port: 3306
        user: root
        password: "123456"
      - name: pg-test
        driver: postgres
        host: 127.0.0.1
        port: 5432
        user: postgres
        password: postgres
        sslmode: disable   # postgres 的 sslmode，默认 disable
```

# cmd: code-line

统计目录下的代码行数，跳过空行和纯注释行，跳过 `node_modules`、产物目录（`dist`/`build`/`target`/`out`/`bin`/`obj`/`coverage`）和隐藏目录/文件（`.git`、`.idea` 等），只统计常见源码后缀。

```shell
## 统计当前目录
./oputils code-line

## 统计指定目录
./oputils code-line -p ./cmd
```

# cmd: sys-scan

扫描 Linux / Windows 服务器，面向业务程序迁移、备份场景，输出 Markdown 报告并可一键打包关联资源。建议使用 root / 管理员运行（普通用户可能读不到其他用户的进程信息与配置文件）。

```shell
## 扫描并生成报告（默认 sys-scan-report.md）
sudo ./oputils sys-scan

## 指定报告路径
sudo ./oputils sys-scan -o /tmp/sys-report.md

## 扫描后直接按报告中的“打包资源清单”打包 tar.gz
sudo ./oputils sys-scan -o /tmp/sys-report.md --pack

## 不重新扫描，直接根据已有报告重新打包（默认 sys-scan-<主机名>-<时间>.tar.gz）
./oputils sys-scan --pack-from /tmp/sys-report.md --tar /tmp/bundle.tar.gz
```

报告包含以下内容：

1. **系统基本信息**：操作系统、内核、CPU 型号/核心数与当前使用率、内存/Swap 总量与占用、系统运行时间、负载（Linux）、磁盘/存储分区使用率。
2. **业务程序（监听服务）**：按程序归类监听端口（Linux 取 `netstat -lntpu`，缺少 netstat 时自动回退 `/proc/net`；Windows 取 `netstat -ano`），列出每个进程的 PID、PPID、UID/用户、可执行文件、工作目录、监听端口与完整启动命令；系统自带服务单独放在“系统监听服务”表格，业务程序优先展示。另按程序汇总扫描时刻的存活 TCP 连接。
3. **Docker 容器（仅 Linux）**：检测到 Docker 且有运行中容器时，执行 `docker ps -q` + `docker inspect` 还原容器配置，在“业务程序”下以“Docker 容器（docker inspect）”小节列出：容器 ID/名称/镜像/状态/创建时间、重启策略、网络模式与容器网络、工作目录、用户、Entrypoint/Cmd/启动命令、端口映射（容器端口→宿主机 IP/端口）、挂载与数据卷（bind/volume/tmpfs）、环境变量（密码/Token/Key 等敏感值脱敏）、非元数据 Labels、Compose 项目/服务/配置文件/工作目录；从容器环境变量（如 `SPRING_DATASOURCE_URL`、`SPRING_REDIS_HOST`/`SPRING_REDIS_PORT`）提取数据库/中间件/第三方端点；把 compose 配置文件、`.env`、以及 bind 挂载中的配置/静态资源/应用目录纳入资源清单。日志、数据目录、命名卷和未识别为配置/应用的 bind 目录默认列出但不打包，避免把 FTP 根目录等超大目录打进归档；Docker 场景下宿主机只做端口转发的 `docker-proxy` 不再重复列入系统监听服务。Windows 不采集 Docker。
4. **程序资源与专项分析**：
   - **nginx**：解析 `-c` 配置或常见默认 `nginx.conf`，递归展开 `include`，列出配置文件、HTML/静态资源目录（`root`/`alias`）、证书密钥、日志路径，以及 `proxy_pass`/`fastcgi_pass` 等反向代理与 upstream 目标。
   - **java / tomcat**：定位 `-jar`、classpath、`-Dspring.config.location`/`--spring.config.additional-location` 等外部配置与工作目录配置；拆包读取 JAR 内 `BOOT-INF/classes`/`WEB-INF/classes` 下的配置文件与 Manifest；从 yml/yaml/properties/json/conf 等配置中提取数据库连接（MySQL/PostgreSQL/Oracle/SQLServer/达梦/人大金仓/ClickHouse 等 JDBC URL）、Redis/Kafka/MQ/ES/Nacos 等中间件、HTTP(S) 等第三方对接地址、本地路径关联，并脱敏密码/Token 等敏感值；Tomcat 额外列出 `conf/`、`webapps`、`setenv.sh` 与 context `docBase`；用该进程存活的 TCP 连接对配置端点做印证（已建立连接 / 端口匹配 / 未发现存活连接）。
   - **redis / mysql / mariadb / postgresql / mongodb**：解析配置文件、数据目录、日志、证书等常见路径。
   - **其他程序**：根据启动参数、工作目录扫描配置文件与关联目录/文件，并复用配置解析提取端点和本地路径。
5. **定时任务**：Linux 列出当前用户 `crontab -l`、`/etc/crontab`、`/etc/cron.d/*`、`/var/spool/cron/*`、`/etc/anacrontab`、`/etc/cron.{hourly,daily,weekly,monthly}` 与 systemd `*.timer`（含启用状态）；Windows 通过计划任务查询列出任务路径、名称、状态、用户、触发类型与执行动作。
6. **开机启动项**：Linux 列出 systemd 已启用服务（解析 `ExecStart`、`User` 等）、SysV `rc*.d/S*` 脚本与 `rc.local`；Windows 列出注册表 Run/RunOnce（含 WOW6432Node）、启动文件夹与自动启动的 Windows 服务。
7. **打包资源清单**：报告末尾固定章节 `## 打包资源清单`，列出默认打包的资源路径（配置文件/配置目录、JAR、HTML/静态资源目录、证书、Docker Compose 配置/`.env`/可打包的 Docker 挂载；日志、数据目录、数据卷、Docker 镜像、可执行文件等只列出不打包）。`--pack` / `--pack-from` 读取该清单生成 tar.gz，目录递归、符号链接按链接保存、自动去重并跳过已被父目录覆盖的子路径；归档内路径保留绝对路径结构（如 `/etc/nginx` → `etc/nginx`，`C:\app` → `C/app`）。

### 扫描流程

```text
sys-scan
 ├─ --pack-from 指定了报告
 │    └─ 解析报告“打包资源清单” → 生成 tar.gz（不重新扫描）
 └─ 正常扫描（Scan）
      ├─ 1. 系统基本信息
      ├─ 2. 端口与连接采集（Linux netstat → /proc/net 回退；Windows netstat -ano）
      ├─ 3. 按监听 PID 读取进程详情 → 业务/系统服务分类归组
      ├─ 4. 业务程序专项分析（nginx/java/tomcat/redis/mysql/postgres/mongo/通用）
      ├─ 5. Docker 容器 inspect（仅 Linux）
      ├─ 6. 定时任务
      ├─ 7. 开机启动项
      └─ 8. 汇总打包资源清单 → 生成 Markdown 报告
 └─ --pack：读取刚生成的报告的“打包资源清单” → 生成 tar.gz
```

1. **入口与参数**：先判断 `--pack-from`，有值则跳过扫描直接按已有 md 打包；否则执行扫描并把报告写入 `--out`（默认 `sys-scan-report.md`），如传 `--pack` 再按报告打包。扫描前会检查权限（非 root/管理员给出提示）。
2. **系统基本信息**：采集 OS 版本、内核、主机名、CPU 型号/核心数与当前占用、内存/Swap 总量与占用、运行时间、负载（Linux）、磁盘分区使用率（过滤 tmpfs/proc 等伪文件系统）。
3. **端口与连接采集**：Linux 先执行 `netstat -lntpu` 取监听端口、`netstat -tnp` 取 ESTABLISHED 连接；netstat 不存在/失败/结果为空时回退解析 `/proc/net/{tcp,tcp6,udp,udp6}`，通过 `/proc/<pid>/fd` 的 `socket:[inode]` 反查 PID，并给出提示。Windows 解析 `netstat -ano` 的 TCP LISTENING、UDP 绑定与 TCP ESTABLISHED。最终得到 `pid → 监听端口` 和 `pid → 存活远端连接`。
4. **进程详情与服务分组**：对每个监听 PID 读取进程详情（Linux 读 `/proc/<pid>/status`、`exe`、`cwd`、`cmdline`；Windows 用 gopsutil 读取），挂上监听端口与存活连接；识别 nginx/java/tomcat/redis/mysql/postgres/mongo，其余按可执行文件名/路径区分业务与系统程序；按可执行文件、工作目录、脚本参数、JAR、配置等归并为服务（同服务多进程合并），重名时附加 PID 区分，业务与系统监听服务分开排序展示。
5. **业务程序专项分析**：
   - nginx：定位 `-c` 配置或默认 `nginx.conf`，递归展开 `include`，解析 `root`/`alias`、证书、日志、代理目标与 upstream；
   - java/tomcat：定位 `-jar`/classpath/Spring 配置位置/工作目录配置，拆包读取 JAR 内配置与 Manifest，Tomcat 额外解析 `catalina.base` 下 `conf`、`webapps`、`setenv.sh`、context `docBase`；
   - redis/mysql/postgres/mongo：在通用资源发现基础上解析各自配置、数据/日志/证书/socket 等路径；
   - 通用程序：从启动参数和工作目录（含 `config`/`conf` 子目录）发现配置文件与关联路径；
   - 所有配置文本统一解析 yml/yaml/properties/json/ini/toml/conf，提取 JDBC 数据库、Redis/Kafka/MQ/ES/Nacos 等中间件、HTTP(S) 等第三方端点及本地路径，并脱敏密码/Token；最后用该服务的存活 TCP 连接印证端点（已建立连接 / 端口匹配 / 未发现存活连接）。
6. **Docker 容器（仅 Linux）**：存在 `docker` 命令时执行 `docker ps -q` + 一次性 `docker inspect` 全部运行中容器，还原容器配置（镜像、状态、重启策略、网络、端口映射、挂载、脱敏后的环境变量、Compose 标签等）；归一化容器环境变量后复用配置解析提取端点；将 Compose 配置文件、`.env` 与可打包的 bind 挂载纳入资源；检测到容器后从系统监听服务中过滤掉仅做端口转发的 `docker-proxy`。Windows 不采集 Docker。
7. **定时任务与开机启动项**：Linux 扫描 crontab/cron.d/spool/anacrontab/cron.hourly~monthly 与 systemd `*.timer`，启动项扫描已启用 systemd 服务、SysV `rc*.d/S*` 与 `rc.local`；Windows 用 PowerShell 计划任务查询与 `reg query`（Run/RunOnce，含 WOW6432Node）、启动文件夹、自动启动 Windows 服务。
8. **打包资源清单与报告**：汇总业务服务和 Docker 容器中标记为可打包的资源路径，清理去重、按路径长度排序并去掉已被父目录覆盖的子路径，得到 `PackPaths`；随后渲染 Markdown 报告（系统信息 → 业务程序含 Docker 小节 → 系统监听服务 → 定时任务 → 开机启动项 → `## 打包资源清单`）。
9. **打包阶段**：只解析报告 `## 打包资源清单` 章节中的路径；跳过不存在路径并记录提示；去重并裁剪父目录已覆盖的子路径；先写 `.tmp` 临时文件，用 gzip+tar 流式写入，顶层符号链接跟随目标打包内容、目录递归、内部符号链接保留链接、特殊文件跳过，并跳过归档自身和临时文件；完成后原子改名为目标 tar.gz 并输出文件/目录数量与大小。归档内路径去掉开头 `/`，Windows 盘符去掉 `:`（如 `/etc/nginx` → `etc/nginx`，`C:\app` → `C/app`）。

**一句话数据流**：`监听端口/连接 → 进程详情 → 业务/系统服务分组 → 专项分析产出资源与端点（含 Linux Docker inspect）→ 定时任务/启动项 → 打包资源清单 → Markdown 报告 → 可选按报告清单流式打 tar.gz`。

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