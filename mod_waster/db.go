package mod_waster

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"net"
	"regexp"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
	_ "github.com/lib/pq"
	"github.com/mizuki1412/go-frame/pkg/library/c"
	"github.com/mizuki1412/go-frame/pkg/service/logkit"
	"github.com/spf13/viper"
)

// 数据库“保活”配置：在 yml 的 waster.db 下配置多个连接，
// 启动时自动检查/创建测试库、建表、灌入约 totalRows 行数据，之后每 5-10 分钟随机读写一次。
const (
	dbConfigKey        = "waster.db"
	defaultDBName      = "oputils"
	defaultTableCount  = 20
	defaultTotalRows   = 100000
	defaultIntervalMin = 5
	defaultIntervalMax = 10
	dbOpTimeout        = 30 * time.Second
	dbConnectTimeout   = 10 * time.Second
	dbRetryInterval    = time.Minute
	seedBatchSize      = 200
	randCharset        = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
)

var dbNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,62}$`)

// DBConfig 对应 yml 中的 waster.db 节点。
type DBConfig struct {
	Enabled     *bool    `mapstructure:"enabled"`
	Database    string   `mapstructure:"database"`
	TableCount  int      `mapstructure:"tableCount"`
	TotalRows   int      `mapstructure:"totalRows"`
	IntervalMin int      `mapstructure:"intervalMin"`
	IntervalMax int      `mapstructure:"intervalMax"`
	Conns       []DBConn `mapstructure:"conns"`
}

// DBConn 单个数据库连接；Database 留空时使用顶层的 waster.db.database。
type DBConn struct {
	Name     string `mapstructure:"name"`
	Driver   string `mapstructure:"driver"`
	Host     string `mapstructure:"host"`
	Port     string `mapstructure:"port"`
	User     string `mapstructure:"user"`
	Password string `mapstructure:"password"`
	Database string `mapstructure:"database"`
	SSLMode  string `mapstructure:"sslmode"`
}

func loadDBConfig() DBConfig {
	return parseDBConfig(viper.GetViper())
}

func parseDBConfig(v *viper.Viper) DBConfig {
	var cfg DBConfig
	if err := v.UnmarshalKey(dbConfigKey, &cfg); err != nil {
		logkit.Info(fmt.Sprintf("解析 %s 配置失败: %v", dbConfigKey, err))
		return DBConfig{}
	}
	return normalizeDBConfig(cfg)
}

func normalizeDBConfig(cfg DBConfig) DBConfig {
	if cfg.Database == "" {
		cfg.Database = defaultDBName
	}
	if cfg.TableCount <= 0 {
		cfg.TableCount = defaultTableCount
	}
	if cfg.TotalRows <= 0 {
		cfg.TotalRows = defaultTotalRows
	}
	if cfg.IntervalMin <= 0 {
		cfg.IntervalMin = defaultIntervalMin
	}
	if cfg.IntervalMax <= 0 {
		cfg.IntervalMax = defaultIntervalMax
	}
	if cfg.IntervalMax < cfg.IntervalMin {
		cfg.IntervalMax = cfg.IntervalMin
	}
	for i := range cfg.Conns {
		conn := &cfg.Conns[i]
		conn.Driver = normalizeDriver(conn.Driver)
		conn.Host = strings.TrimSpace(conn.Host)
		conn.Port = strings.TrimSpace(conn.Port)
		conn.User = strings.TrimSpace(conn.User)
		conn.Database = strings.TrimSpace(conn.Database)
		conn.SSLMode = strings.ToLower(strings.TrimSpace(conn.SSLMode))
		if conn.Database == "" {
			conn.Database = cfg.Database
		}
		if conn.Port == "" {
			switch conn.Driver {
			case "mysql":
				conn.Port = "3306"
			case "postgres":
				conn.Port = "5432"
			}
		}
		if conn.SSLMode == "" {
			conn.SSLMode = "disable"
		}
		if conn.Name == "" {
			conn.Name = fmt.Sprintf("%s-%d", conn.Driver, i+1)
		}
	}
	return cfg
}

func normalizeDriver(driver string) string {
	switch strings.ToLower(strings.TrimSpace(driver)) {
	case "mysql":
		return "mysql"
	case "postgres", "postgresql", "pgsql", "pg":
		return "postgres"
	default:
		return strings.ToLower(strings.TrimSpace(driver))
	}
}

func (c DBConn) validate() error {
	switch c.Driver {
	case "mysql", "postgres":
	default:
		return fmt.Errorf("不支持的 driver %q（支持 mysql/postgres）", c.Driver)
	}
	if c.Host == "" {
		return errors.New("host 不能为空")
	}
	if c.User == "" {
		return errors.New("user 不能为空")
	}
	if err := validateDBName(c.Database); err != nil {
		return err
	}
	switch c.SSLMode {
	case "", "disable", "require", "verify-ca", "verify-full":
	default:
		return fmt.Errorf("不支持的 sslmode %q", c.SSLMode)
	}
	return nil
}

func validateDBName(name string) error {
	if !dbNamePattern.MatchString(name) {
		return fmt.Errorf("数据库名 %q 不合法（仅允许字母、数字、下划线，且不以数字开头）", name)
	}
	return nil
}

// startDBWaster 读取配置并为每个数据库连接启动一个保活协程。
func startDBWaster() {
	cfg := loadDBConfig()
	if cfg.Enabled != nil && !*cfg.Enabled {
		logkit.Info("数据库读写已关闭 (waster.db.enabled=false)")
		return
	}
	if len(cfg.Conns) == 0 {
		logkit.Info("未配置 waster.db.conns，跳过数据库读写")
		return
	}
	for i := range cfg.Conns {
		conn := cfg.Conns[i]
		if err := conn.validate(); err != nil {
			logkit.Info(fmt.Sprintf("数据库连接 %s 配置错误: %v，已跳过", conn.Name, err))
			continue
		}
		w := newDBWorker(conn, cfg)
		c.RecoverGoFuncWrapper(w.run)
		logkit.Info(fmt.Sprintf("数据库读写已启动: %s (%s %s:%s/%s)，每 %d-%d 分钟随机读写一次",
			conn.Name, conn.Driver, conn.Host, conn.Port, conn.Database, cfg.IntervalMin, cfg.IntervalMax))
	}
}

type dbWorker struct {
	conn         DBConn
	cfg          DBConfig
	db           *sql.DB
	tables       []string
	rowsPerTable []int
}

func newDBWorker(conn DBConn, cfg DBConfig) *dbWorker {
	tables := make([]string, cfg.TableCount)
	for i := range tables {
		tables[i] = fmt.Sprintf("waster_%02d", i+1)
	}
	return &dbWorker{
		conn:         conn,
		cfg:          cfg,
		tables:       tables,
		rowsPerTable: distributeRows(cfg.TotalRows, cfg.TableCount),
	}
}

// distributeRows 把 total 行尽量均匀地分到 count 张表，余数依次分给靠前的表。
func distributeRows(total, count int) []int {
	if count <= 0 {
		return nil
	}
	rows := make([]int, count)
	base := total / count
	rem := total % count
	for i := range rows {
		rows[i] = base
		if i < rem {
			rows[i]++
		}
	}
	return rows
}

func randomInterval(minMin, maxMin int) time.Duration {
	if minMin <= 0 {
		minMin = defaultIntervalMin
	}
	if maxMin < minMin {
		maxMin = minMin
	}
	minD := time.Duration(minMin) * time.Minute
	if maxMin == minMin {
		return minD
	}
	span := time.Duration(maxMin-minMin)*time.Minute + time.Nanosecond
	return minD + time.Duration(rand.Int63n(int64(span)))
}

func (w *dbWorker) run() {
	w.connectWithRetry()
	for {
		wait := randomInterval(w.cfg.IntervalMin, w.cfg.IntervalMax)
		logkit.Info(fmt.Sprintf("[db] %s 下次读写将在约 %s 后", w.conn.Name, wait.Round(time.Second)))
		time.Sleep(wait)
		if err := w.tick(); err != nil {
			logkit.Info(fmt.Sprintf("[db] %s 读写失败: %v，稍后重新检查数据库", w.conn.Name, err))
			w.close()
			w.connectWithRetry()
		}
	}
}

func (w *dbWorker) connectWithRetry() {
	for {
		if err := w.ensure(); err == nil {
			return
		} else {
			logkit.Info(fmt.Sprintf("[db] %s 初始化失败: %v，%s 后重试", w.conn.Name, err, dbRetryInterval))
		}
		time.Sleep(dbRetryInterval)
	}
}

func (w *dbWorker) close() {
	if w.db != nil {
		_ = w.db.Close()
		w.db = nil
	}
}

// ensure 检查数据库是否存在（不存在则创建），连上目标库后补齐表结构并灌入初始数据。
func (w *dbWorker) ensure() error {
	w.close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	admin, err := w.openAdmin()
	if err != nil {
		return err
	}
	exists, err := w.databaseExists(ctx, admin)
	if err != nil {
		_ = admin.Close()
		return fmt.Errorf("检查数据库 %s 失败: %w", w.conn.Database, err)
	}
	if !exists {
		if err := w.createDatabase(ctx, admin); err != nil {
			_ = admin.Close()
			// 并发创建时可能已被其他实例建好，复查一次
			if reExists, reErr := w.databaseExists(ctx, admin); reErr == nil && reExists {
				exists = true
			} else {
				return fmt.Errorf("创建数据库 %s 失败: %w", w.conn.Database, err)
			}
		}
	}
	_ = admin.Close()
	if exists {
		logkit.Info(fmt.Sprintf("[db] %s 数据库 %s 已存在", w.conn.Name, w.conn.Database))
	} else {
		logkit.Info(fmt.Sprintf("[db] %s 已创建数据库 %s", w.conn.Name, w.conn.Database))
	}

	db, err := w.openTarget()
	if err != nil {
		return err
	}
	db.SetMaxOpenConns(3)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(30 * time.Minute)
	w.db = db

	for _, table := range w.tables {
		ok, err := w.tableExists(ctx, table)
		if err != nil {
			return fmt.Errorf("检查表 %s 失败: %w", table, err)
		}
		if ok {
			continue
		}
		for _, stmt := range createTableSQL(w.conn.Driver, table) {
			if _, err := db.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("创建表 %s 失败: %w", table, err)
			}
		}
		logkit.Info(fmt.Sprintf("[db] %s 已创建表 %s", w.conn.Name, table))
	}

	total := 0
	seeded := 0
	for i, table := range w.tables {
		var cnt int64
		q := "SELECT COUNT(*) FROM " + quoteIdentByDriver(w.conn.Driver, table)
		if err := db.QueryRowContext(ctx, q).Scan(&cnt); err != nil {
			return fmt.Errorf("统计表 %s 行数失败: %w", table, err)
		}
		need := w.rowsPerTable[i] - int(cnt)
		if need <= 0 {
			total += int(cnt)
			continue
		}
		if err := w.seedTable(ctx, table, need); err != nil {
			return fmt.Errorf("初始化表 %s 数据失败: %w", table, err)
		}
		seeded += need
		total += int(cnt) + need
	}
	if seeded > 0 {
		logkit.Info(fmt.Sprintf("[db] %s 初始化数据完成: 新增 %d 行，当前共 %d 行", w.conn.Name, seeded, total))
	} else {
		logkit.Info(fmt.Sprintf("[db] %s 数据已就绪: 当前共 %d 行", w.conn.Name, total))
	}
	return nil
}

func (w *dbWorker) openAdmin() (*sql.DB, error) {
	var candidates []string
	if w.conn.Driver == "mysql" {
		// MySQL 建库时不需要先选库
		candidates = []string{""}
	} else {
		// PostgreSQL 建库需先连到一个已存在的维护库
		candidates = []string{"postgres", "template1"}
	}
	var lastErr error
	for _, name := range candidates {
		db, err := sql.Open(w.conn.Driver, dataSourceName(w.conn, name))
		if err != nil {
			lastErr = err
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		err = db.PingContext(ctx)
		cancel()
		if err == nil {
			return db, nil
		}
		_ = db.Close()
		lastErr = err
	}
	return nil, fmt.Errorf("连接数据库服务失败: %w", lastErr)
}

func (w *dbWorker) openTarget() (*sql.DB, error) {
	db, err := sql.Open(w.conn.Driver, dataSourceName(w.conn, w.conn.Database))
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("连接数据库 %s 失败: %w", w.conn.Database, err)
	}
	return db, nil
}

func (w *dbWorker) databaseExists(ctx context.Context, db *sql.DB) (bool, error) {
	var cnt int
	var err error
	if w.conn.Driver == "mysql" {
		err = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = ?", w.conn.Database).Scan(&cnt)
	} else {
		err = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM pg_database WHERE datname = $1", w.conn.Database).Scan(&cnt)
	}
	return cnt > 0, err
}

func (w *dbWorker) createDatabase(ctx context.Context, db *sql.DB) error {
	name := quoteIdentByDriver(w.conn.Driver, w.conn.Database)
	if w.conn.Driver == "mysql" {
		_, err := db.ExecContext(ctx, "CREATE DATABASE IF NOT EXISTS "+name+" DEFAULT CHARACTER SET utf8mb4")
		return err
	}
	_, err := db.ExecContext(ctx, "CREATE DATABASE "+name)
	return err
}

func (w *dbWorker) tableExists(ctx context.Context, table string) (bool, error) {
	var cnt int
	var err error
	if w.conn.Driver == "mysql" {
		err = w.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ?", table).Scan(&cnt)
	} else {
		err = w.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = current_schema() AND table_name = $1", table).Scan(&cnt)
	}
	return cnt > 0, err
}

// tick 一轮读写：随机挑一张表，写入若干行、更新若干行、清理新增的旧行，再统计并查询几行。
func (w *dbWorker) tick() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*dbOpTimeout)
	defer cancel()

	idx := rand.Intn(len(w.tables))
	table := w.tables[idx]
	qtable := quoteIdentByDriver(w.conn.Driver, table)

	inserted, err := w.insertRandomRows(ctx, table, 1+rand.Intn(5))
	if err != nil {
		return fmt.Errorf("写入 %s 失败: %w", table, err)
	}
	updated, err := w.updateRandomRows(ctx, table, 1+rand.Intn(3))
	if err != nil {
		return fmt.Errorf("更新 %s 失败: %w", table, err)
	}
	deleted, err := w.trimSurplusRows(ctx, table, w.rowsPerTable[idx], inserted)
	if err != nil {
		return fmt.Errorf("清理 %s 失败: %w", table, err)
	}

	var total int64
	if err := w.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+qtable).Scan(&total); err != nil {
		return fmt.Errorf("统计 %s 行数失败: %w", table, err)
	}
	query := "SELECT " + selectColumns(w.conn.Driver) + " FROM " + qtable +
		" WHERE " + quoteIdentByDriver(w.conn.Driver, "status") + " = " + placeholder(w.conn.Driver, 1) +
		" ORDER BY " + quoteIdentByDriver(w.conn.Driver, "id") + " DESC LIMIT 3"
	rows, err := w.db.QueryContext(ctx, query, rand.Intn(4))
	if err != nil {
		return fmt.Errorf("查询 %s 失败: %w", table, err)
	}
	read := 0
	for rows.Next() {
		var (
			id                        int64
			name, code, payload       string
			status                    int
			amount                    float64
			createdAt, updatedAtValue time.Time
		)
		if err := rows.Scan(&id, &name, &code, &status, &amount, &payload, &createdAt, &updatedAtValue); err != nil {
			_ = rows.Close()
			return fmt.Errorf("读取 %s 结果失败: %w", table, err)
		}
		read++
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	logkit.Info(fmt.Sprintf("[db] %s 读写完成: 表=%s 写入=%d 更新=%d 清理=%d 读到=%d 当前行数=%d",
		w.conn.Name, table, inserted, updated, deleted, read, total))
	return nil
}

// seedTable 分批写入 need 行模拟数据。
func (w *dbWorker) seedTable(ctx context.Context, table string, need int) error {
	cols := []string{"name", "code", "status", "amount", "payload", "created_at", "updated_at"}
	now := time.Now()
	for need > 0 {
		batch := seedBatchSize
		if need < batch {
			batch = need
		}
		query := insertRowsSQL(w.conn.Driver, table, cols, batch)
		args := make([]any, 0, batch*len(cols))
		for i := 0; i < batch; i++ {
			row := randomSampleRow(now)
			args = append(args, row.name, row.code, row.status, row.amount, row.payload, row.createdAt, row.updatedAt)
		}
		tx, err := w.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			_ = tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		need -= batch
	}
	return nil
}

func (w *dbWorker) insertRandomRows(ctx context.Context, table string, n int) (int, error) {
	cols := []string{"name", "code", "status", "amount", "payload", "created_at", "updated_at"}
	query := insertRowsSQL(w.conn.Driver, table, cols, n)
	now := time.Now()
	args := make([]any, 0, n*len(cols))
	for i := 0; i < n; i++ {
		row := randomSampleRow(now)
		args = append(args, row.name, row.code, row.status, row.amount, row.payload, row.createdAt, row.updatedAt)
	}
	if _, err := w.db.ExecContext(ctx, query, args...); err != nil {
		return 0, err
	}
	return n, nil
}

func (w *dbWorker) updateRandomRows(ctx context.Context, table string, n int) (int, error) {
	driver := w.conn.Driver
	qtable := quoteIdentByDriver(driver, table)
	orderExpr := "RAND()"
	if driver == "postgres" {
		orderExpr = "RANDOM()"
	}
	selectID := "SELECT " + quoteIdentByDriver(driver, "id") + " FROM " + qtable + " ORDER BY " + orderExpr + " LIMIT 1"
	updateSQL := "UPDATE " + qtable + " SET " +
		quoteIdentByDriver(driver, "status") + " = " + placeholder(driver, 1) + ", " +
		quoteIdentByDriver(driver, "amount") + " = " + placeholder(driver, 2) + ", " +
		quoteIdentByDriver(driver, "payload") + " = " + placeholder(driver, 3) + ", " +
		quoteIdentByDriver(driver, "updated_at") + " = " + placeholder(driver, 4) +
		" WHERE " + quoteIdentByDriver(driver, "id") + " = " + placeholder(driver, 5)

	updated := 0
	for i := 0; i < n; i++ {
		var id int64
		err := w.db.QueryRowContext(ctx, selectID).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return updated, err
		}
		if _, err := w.db.ExecContext(ctx, updateSQL, rand.Intn(4), randomAmount(), randString(32+rand.Intn(33)), time.Now(), id); err != nil {
			return updated, err
		}
		updated++
	}
	return updated, nil
}

// trimSurplusRows 删除插入后多出来的最旧行，让总行数保持在初始规模附近。
// 初始灌入的行 id 为 1..baseRows，后续新增行 id 都大于 baseRows。
func (w *dbWorker) trimSurplusRows(ctx context.Context, table string, baseRows, maxDelete int) (int, error) {
	driver := w.conn.Driver
	qtable := quoteIdentByDriver(driver, table)
	qid := quoteIdentByDriver(driver, "id")
	selectID := "SELECT " + qid + " FROM " + qtable + " WHERE " + qid + " > " + placeholder(driver, 1) +
		" ORDER BY " + qid + " ASC LIMIT 1"
	deleteSQL := "DELETE FROM " + qtable + " WHERE " + qid + " = " + placeholder(driver, 1)

	deleted := 0
	for i := 0; i < maxDelete; i++ {
		var id int64
		err := w.db.QueryRowContext(ctx, selectID, baseRows).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			break
		}
		if err != nil {
			return deleted, err
		}
		if _, err := w.db.ExecContext(ctx, deleteSQL, id); err != nil {
			return deleted, err
		}
		deleted++
	}
	return deleted, nil
}

type sampleRow struct {
	name      string
	code      string
	status    int
	amount    float64
	payload   string
	createdAt time.Time
	updatedAt time.Time
}

func randomSampleRow(now time.Time) sampleRow {
	created := now.Add(-time.Duration(rand.Int63n(int64(90 * 24 * time.Hour))))
	return sampleRow{
		name:      "user_" + randString(8),
		code:      strings.ToUpper(randString(12)),
		status:    rand.Intn(4),
		amount:    randomAmount(),
		payload:   randString(32 + rand.Intn(33)),
		createdAt: created,
		updatedAt: created.Add(time.Duration(rand.Int63n(int64(now.Sub(created) + time.Second)))),
	}
}

func randomAmount() float64 {
	return math.Round(rand.Float64()*100000*100) / 100
}

func randString(n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = randCharset[rand.Intn(len(randCharset))]
	}
	return string(b)
}

func dataSourceName(conn DBConn, dbName string) string {
	if conn.Driver == "mysql" {
		return mysqlDSN(conn, dbName)
	}
	return postgresDSN(conn, dbName)
}

func mysqlDSN(conn DBConn, dbName string) string {
	cfg := mysql.NewConfig()
	cfg.User = conn.User
	cfg.Passwd = conn.Password
	cfg.Net = "tcp"
	cfg.Addr = net.JoinHostPort(conn.Host, conn.Port)
	cfg.DBName = dbName
	cfg.ParseTime = true
	cfg.Loc = time.Local
	cfg.Timeout = dbConnectTimeout
	cfg.ReadTimeout = dbOpTimeout
	cfg.WriteTimeout = dbOpTimeout
	cfg.Params = map[string]string{}
	_ = cfg.Apply(mysql.Charset("utf8mb4", ""))
	return cfg.FormatDSN()
}

func postgresDSN(conn DBConn, dbName string) string {
	ssl := conn.SSLMode
	if ssl == "" {
		ssl = "disable"
	}
	return fmt.Sprintf("host=%s port=%s user=%s password=%s dbname=%s sslmode=%s connect_timeout=%d",
		quotePGValue(conn.Host), quotePGValue(conn.Port), quotePGValue(conn.User), quotePGValue(conn.Password),
		quotePGValue(dbName), ssl, int(dbConnectTimeout/time.Second))
}

// quotePGValue 按 libpq 关键字/值形式的规则转义 DSN 值。
func quotePGValue(v string) string {
	if v == "" {
		return v
	}
	if strings.ContainsAny(v, " \t\n\r'\\") {
		v = strings.ReplaceAll(v, `\`, `\\`)
		v = strings.ReplaceAll(v, `'`, `\'`)
		return "'" + v + "'"
	}
	return v
}

func quoteIdentByDriver(driver, name string) string {
	if driver == "mysql" {
		return "`" + strings.ReplaceAll(name, "`", "``") + "`"
	}
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func placeholder(driver string, n int) string {
	if driver == "mysql" {
		return "?"
	}
	return fmt.Sprintf("$%d", n)
}

func selectColumns(driver string) string {
	cols := []string{"id", "name", "code", "status", "amount", "payload", "created_at", "updated_at"}
	quoted := make([]string, len(cols))
	for i, col := range cols {
		quoted[i] = quoteIdentByDriver(driver, col)
	}
	return strings.Join(quoted, ", ")
}

func createTableSQL(driver, table string) []string {
	q := quoteIdentByDriver(driver, table)
	if driver == "mysql" {
		return []string{fmt.Sprintf(
			"CREATE TABLE IF NOT EXISTS %s (`id` BIGINT NOT NULL AUTO_INCREMENT, `name` VARCHAR(64) NOT NULL, `code` VARCHAR(32) NOT NULL, `status` TINYINT NOT NULL DEFAULT 0, `amount` DECIMAL(12,2) NOT NULL DEFAULT 0, `payload` VARCHAR(512) NOT NULL DEFAULT '', `created_at` DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP, `updated_at` DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP, PRIMARY KEY (`id`), KEY `idx_status` (`status`), KEY `idx_created_at` (`created_at`)) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4", q)}
	}
	return []string{
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s ("id" BIGSERIAL PRIMARY KEY, "name" VARCHAR(64) NOT NULL, "code" VARCHAR(32) NOT NULL, "status" SMALLINT NOT NULL DEFAULT 0, "amount" NUMERIC(12,2) NOT NULL DEFAULT 0, "payload" VARCHAR(512) NOT NULL DEFAULT '', "created_at" TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP, "updated_at" TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP)`, q),
		fmt.Sprintf(`CREATE INDEX IF NOT EXISTS %s ON %s ("status")`, quoteIdentByDriver("postgres", "idx_"+table+"_status"), q),
		fmt.Sprintf(`CREATE INDEX IF NOT EXISTS %s ON %s ("created_at")`, quoteIdentByDriver("postgres", "idx_"+table+"_created_at"), q),
	}
}

func insertRowsSQL(driver, table string, cols []string, rowCount int) string {
	var sb strings.Builder
	sb.WriteString("INSERT INTO ")
	sb.WriteString(quoteIdentByDriver(driver, table))
	sb.WriteString(" (")
	for i, col := range cols {
		if i > 0 {
			sb.WriteString(", ")
		}
		sb.WriteString(quoteIdentByDriver(driver, col))
	}
	sb.WriteString(") VALUES ")
	n := 1
	for r := 0; r < rowCount; r++ {
		if r > 0 {
			sb.WriteString(", ")
		}
		sb.WriteString("(")
		for j := range cols {
			if j > 0 {
				sb.WriteString(", ")
			}
			sb.WriteString(placeholder(driver, n))
			n++
		}
		sb.WriteString(")")
	}
	return sb.String()
}
