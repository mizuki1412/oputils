package dbutil

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	_ "github.com/go-sql-driver/mysql"
	_ "github.com/lib/pq"
)

// PingResult 数据库探活结果。
type PingResult struct {
	Driver    string `json:"driver"`
	LatencyMS int64  `json:"latency_ms"`
}

// Ping 建立连接并执行只读探活（SELECT 1），ctx 控制总超时；conn.Database 必须非空。
func Ping(ctx context.Context, conn Conn, connectTimeout time.Duration) (PingResult, error) {
	if err := conn.Validate(); err != nil {
		return PingResult{}, err
	}
	if connectTimeout <= 0 {
		connectTimeout = 5 * time.Second
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, connectTimeout)
		defer cancel()
	}
	dsn := BuildDSN(conn, conn.Database, connectTimeout, connectTimeout)
	db, err := sql.Open(conn.Driver, dsn)
	if err != nil {
		return PingResult{}, fmt.Errorf("打开数据库失败: %w", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	start := time.Now()
	if err := db.PingContext(ctx); err != nil {
		return PingResult{}, fmt.Errorf("连接失败: %w", err)
	}
	var one int
	if err := db.QueryRowContext(ctx, "SELECT 1").Scan(&one); err != nil {
		return PingResult{}, fmt.Errorf("探活查询失败: %w", err)
	}
	return PingResult{Driver: conn.Driver, LatencyMS: time.Since(start).Milliseconds()}, nil
}
