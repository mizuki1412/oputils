package dbutil

import (
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
)

func TestConnValidate(t *testing.T) {
	ok := Conn{Name: "a", Driver: "mysql", Host: "127.0.0.1", Port: "3306", User: "root", Database: "oputils", SSLMode: "disable"}
	if err := ok.Validate(); err != nil {
		t.Errorf("合法配置校验失败: %v", err)
	}
	bad := []Conn{
		{Driver: "oracle", Host: "h", User: "u", Database: "oputils"},
		{Driver: "mysql", Host: "", User: "u", Database: "oputils"},
		{Driver: "mysql", Host: "h", User: "", Database: "oputils"},
		{Driver: "mysql", Host: "h", User: "u", Database: "bad-name;drop"},
		{Driver: "postgres", Host: "h", User: "u", Database: "oputils", SSLMode: "bogus"},
	}
	for _, c := range bad {
		if err := c.Validate(); err == nil {
			t.Errorf("非法配置未被拦截: %+v", c)
		}
	}
}

func TestMySQLDSN(t *testing.T) {
	conn := Conn{Driver: "mysql", Host: "10.0.0.1", Port: "3306", User: "root", Password: "p@ss:word/?#"}
	dsn := MySQLDSN(conn, "oputils", 10*time.Second, 30*time.Second)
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
	conn := Conn{Driver: "postgres", Host: "10.0.0.2", Port: "5432", User: "pg", Password: "a b'c\\d", Database: "oputils", SSLMode: "disable"}
	dsn := PostgresDSN(conn, "oputils", 10*time.Second)
	want := `host=10.0.0.2 port=5432 user=pg password='a b\'c\\d' dbname=oputils sslmode=disable connect_timeout=10`
	if dsn != want {
		t.Errorf("pg DSN = %q, want %q", dsn, want)
	}
}
