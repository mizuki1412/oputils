package mod_waster

import (
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/spf13/viper"
)

func TestParseDBConfig(t *testing.T) {
	raw := `
waster:
  db:
    database: oputils
    tableCount: 20
    totalRows: 100000
    intervalMin: 5
    intervalMax: 10
    conns:
      - name: mysql-1
        driver: mysql
        host: 10.0.0.1
        port: 3306
        user: root
        password: "p@ss word"
      - driver: PostgreSQL
        host: 10.0.0.2
        port: 5432
        user: postgres
        password: secret
        database: customdb
      - driver: pg
        host: 10.0.0.3
        user: pguser
        password: x
        sslmode: require
`
	v := viper.New()
	v.SetConfigType("yaml")
	if err := v.ReadConfig(strings.NewReader(raw)); err != nil {
		t.Fatal(err)
	}
	cfg := parseDBConfig(v)

	if cfg.Database != "oputils" || cfg.TableCount != 20 || cfg.TotalRows != 100000 || cfg.IntervalMin != 5 || cfg.IntervalMax != 10 {
		t.Fatalf("顶层配置解析错误: %+v", cfg)
	}
	if len(cfg.Conns) != 3 {
		t.Fatalf("连接数 = %d, want 3", len(cfg.Conns))
	}
	c0 := cfg.Conns[0]
	if c0.Name != "mysql-1" || c0.Driver != "mysql" || c0.Password != "p@ss word" || c0.Database != "oputils" || c0.SSLMode != "disable" {
		t.Errorf("conns[0] = %+v", c0)
	}
	c1 := cfg.Conns[1]
	if c1.Name != "postgres-2" || c1.Driver != "postgres" || c1.Database != "customdb" || c1.SSLMode != "disable" {
		t.Errorf("conns[1] = %+v", c1)
	}
	c2 := cfg.Conns[2]
	if c2.Driver != "postgres" || c2.Port != "5432" || c2.Database != "oputils" || c2.SSLMode != "require" {
		t.Errorf("conns[2] = %+v", c2)
	}
}

func TestNormalizeDBConfigDefaults(t *testing.T) {
	cfg := normalizeDBConfig(DBConfig{IntervalMin: 8, IntervalMax: 3, Conns: []DBConn{{Driver: "mysql", Host: "h", User: "u", Port: "3307"}}})
	if cfg.Database != defaultDBName || cfg.TableCount != defaultTableCount || cfg.TotalRows != defaultTotalRows {
		t.Errorf("默认值错误: %+v", cfg)
	}
	if cfg.IntervalMin != 8 || cfg.IntervalMax != 8 {
		t.Errorf("间隔归一错误: %d-%d", cfg.IntervalMin, cfg.IntervalMax)
	}
	if got := cfg.Conns[0].Name; got != "mysql-1" {
		t.Errorf("默认连接名 = %q", got)
	}
}

func TestDBConnValidate(t *testing.T) {
	ok := DBConn{Name: "a", Driver: "mysql", Host: "127.0.0.1", Port: "3306", User: "root", Database: "oputils", SSLMode: "disable"}
	if err := ok.validate(); err != nil {
		t.Errorf("合法配置校验失败: %v", err)
	}
	bad := []DBConn{
		{Driver: "oracle", Host: "h", User: "u", Database: "oputils"},
		{Driver: "mysql", Host: "", User: "u", Database: "oputils"},
		{Driver: "mysql", Host: "h", User: "", Database: "oputils"},
		{Driver: "mysql", Host: "h", User: "u", Database: "bad-name;drop"},
		{Driver: "postgres", Host: "h", User: "u", Database: "oputils", SSLMode: "bogus"},
	}
	for _, c := range bad {
		if err := c.validate(); err == nil {
			t.Errorf("非法配置未被拦截: %+v", c)
		}
	}
}

func TestDistributeRows(t *testing.T) {
	rows := distributeRows(100000, 20)
	if len(rows) != 20 {
		t.Fatalf("表数量 = %d", len(rows))
	}
	sum := 0
	for _, r := range rows {
		if r != 5000 {
			t.Errorf("每表行数 = %d, want 5000", r)
		}
		sum += r
	}
	if sum != 100000 {
		t.Errorf("总行数 = %d", sum)
	}

	rows = distributeRows(100001, 20)
	sum = 0
	for i, r := range rows {
		want := 5000
		if i == 0 {
			want = 5001
		}
		if r != want {
			t.Errorf("rows[%d] = %d, want %d", i, r, want)
		}
		sum += r
	}
	if sum != 100001 {
		t.Errorf("总行数 = %d", sum)
	}
}

func TestRandomInterval(t *testing.T) {
	for i := 0; i < 500; i++ {
		d := randomInterval(5, 10)
		if d < 5*time.Minute || d > 10*time.Minute {
			t.Fatalf("间隔 %s 超出 5-10 分钟", d)
		}
	}
	if d := randomInterval(5, 5); d != 5*time.Minute {
		t.Errorf("固定间隔 = %s, want 5m", d)
	}
	if d := randomInterval(10, 5); d != 10*time.Minute {
		t.Errorf("反向区间 = %s, want 10m", d)
	}
}

func TestMySQLDSN(t *testing.T) {
	conn := DBConn{Driver: "mysql", Host: "10.0.0.1", Port: "3306", User: "root", Password: "p@ss:word/?#"}
	dsn := mysqlDSN(conn, "oputils")
	parsed, err := mysql.ParseDSN(dsn)
	if err != nil {
		t.Fatalf("MySQL DSN 解析失败: %v", err)
	}
	if parsed.User != "root" || parsed.Passwd != conn.Password || parsed.DBName != "oputils" || parsed.Addr != "10.0.0.1:3306" {
		t.Errorf("DSN 解析结果不符: %+v", parsed)
	}
	if !parsed.ParseTime {
		t.Errorf("ParseTime 未开启")
	}
	if !strings.Contains(dsn, "charset=utf8mb4") {
		t.Errorf("DSN 未设置 utf8mb4: %q", dsn)
	}
}

func TestPostgresDSN(t *testing.T) {
	conn := DBConn{Driver: "postgres", Host: "10.0.0.2", Port: "5432", User: "pg", Password: "a b'c\\d", Database: "oputils", SSLMode: "disable"}
	dsn := postgresDSN(conn, "oputils")
	want := `host=10.0.0.2 port=5432 user=pg password='a b\'c\\d' dbname=oputils sslmode=disable connect_timeout=10`
	if dsn != want {
		t.Errorf("pg DSN = %q, want %q", dsn, want)
	}
}

func TestCreateTableSQL(t *testing.T) {
	mysqlSQL := createTableSQL("mysql", "waster_01")
	if len(mysqlSQL) != 1 || !strings.Contains(mysqlSQL[0], "CREATE TABLE IF NOT EXISTS `waster_01`") || !strings.Contains(mysqlSQL[0], "AUTO_INCREMENT") {
		t.Errorf("mysql 建表 SQL 异常: %v", mysqlSQL)
	}
	pgSQL := createTableSQL("postgres", "waster_01")
	if len(pgSQL) != 3 || !strings.Contains(pgSQL[0], `CREATE TABLE IF NOT EXISTS "waster_01"`) || !strings.Contains(pgSQL[0], "BIGSERIAL") {
		t.Errorf("postgres 建表 SQL 异常: %v", pgSQL)
	}
}

func TestInsertRowsSQL(t *testing.T) {
	cols := []string{"name", "code"}
	my := insertRowsSQL("mysql", "waster_01", cols, 2)
	if my != "INSERT INTO `waster_01` (`name`, `code`) VALUES (?, ?), (?, ?)" {
		t.Errorf("mysql insert SQL = %q", my)
	}
	pg := insertRowsSQL("postgres", "waster_01", cols, 2)
	if pg != `INSERT INTO "waster_01" ("name", "code") VALUES ($1, $2), ($3, $4)` {
		t.Errorf("postgres insert SQL = %q", pg)
	}
}
