package dbutil

import (
	"errors"
	"fmt"
	"net"
	"regexp"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
)

// Conn 单条数据库连接配置，对应 yml 中的连接节点。
type Conn struct {
	Name     string `mapstructure:"name"`
	Driver   string `mapstructure:"driver"`
	Host     string `mapstructure:"host"`
	Port     string `mapstructure:"port"`
	User     string `mapstructure:"user"`
	Password string `mapstructure:"password"`
	Database string `mapstructure:"database"`
	SSLMode  string `mapstructure:"sslmode"`
}

var dbNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,62}$`)

// Validate 校验驱动、地址、库名与 sslmode 是否合法。
func (c Conn) Validate() error {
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
	if err := ValidateDBName(c.Database); err != nil {
		return err
	}
	switch c.SSLMode {
	case "", "disable", "require", "verify-ca", "verify-full":
	default:
		return fmt.Errorf("不支持的 sslmode %q", c.SSLMode)
	}
	return nil
}

// ValidateDBName 校验库名仅允许字母、数字、下划线且不以数字开头。
func ValidateDBName(name string) error {
	if !dbNamePattern.MatchString(name) {
		return fmt.Errorf("数据库名 %q 不合法（仅允许字母、数字、下划线，且不以数字开头）", name)
	}
	return nil
}

// BuildDSN 按驱动生成连接串；connectTimeout 为连接超时，opTimeout 为读写超时（仅 mysql 使用）。
func BuildDSN(conn Conn, dbName string, connectTimeout, opTimeout time.Duration) string {
	if conn.Driver == "mysql" {
		return MySQLDSN(conn, dbName, connectTimeout, opTimeout)
	}
	return PostgresDSN(conn, dbName, connectTimeout)
}

// MySQLDSN 生成 MySQL DSN，固定开启 ParseTime、utf8mb4 与本地时区。
func MySQLDSN(conn Conn, dbName string, connectTimeout, opTimeout time.Duration) string {
	cfg := mysql.NewConfig()
	cfg.User = conn.User
	cfg.Passwd = conn.Password
	cfg.Net = "tcp"
	cfg.Addr = net.JoinHostPort(conn.Host, conn.Port)
	cfg.DBName = dbName
	cfg.ParseTime = true
	cfg.Loc = time.Local
	cfg.Timeout = connectTimeout
	cfg.ReadTimeout = opTimeout
	cfg.WriteTimeout = opTimeout
	cfg.Params = map[string]string{}
	_ = cfg.Apply(mysql.Charset("utf8mb4", ""))
	return cfg.FormatDSN()
}

// PostgresDSN 生成 lib/pq 关键字形式的 DSN。
func PostgresDSN(conn Conn, dbName string, connectTimeout time.Duration) string {
	ssl := conn.SSLMode
	if ssl == "" {
		ssl = "disable"
	}
	return fmt.Sprintf("host=%s port=%s user=%s password=%s dbname=%s sslmode=%s connect_timeout=%d",
		quotePGValue(conn.Host), quotePGValue(conn.Port), quotePGValue(conn.User), quotePGValue(conn.Password),
		quotePGValue(dbName), ssl, int(connectTimeout/time.Second))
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

// QuoteIdent 按驱动给标识符加引号并转义。
func QuoteIdent(driver, name string) string {
	if driver == "mysql" {
		return "`" + strings.ReplaceAll(name, "`", "``") + "`"
	}
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

// Placeholder 返回第 n 个参数占位符。
func Placeholder(driver string, n int) string {
	if driver == "mysql" {
		return "?"
	}
	return fmt.Sprintf("$%d", n)
}
