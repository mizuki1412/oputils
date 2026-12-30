package mod_agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"oputils/common/dbutil"
)

func TestTCPCheck(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	env := &checkEnv{dbConns: map[string]dbutil.Conn{}}
	spec := CheckSpec{
		ID: "tcp-1", Type: CheckTCP, IntervalS: 10, TimeoutS: 2,
		Params: json.RawMessage(fmt.Sprintf(`{"host":"127.0.0.1","port":%d}`, port)),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if out := env.Execute(ctx, spec); out.Failed || out.Degraded || out.Error != "" {
		t.Fatalf("端口监听时应探活成功: %+v", out)
	}
	_ = ln.Close()
	ctx2, cancel2 := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel2()
	if out := env.Execute(ctx2, spec); !out.Failed {
		t.Fatalf("端口关闭后应探活失败: %+v", out)
	}
}

func TestHTTPCheck(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			_, _ = w.Write([]byte("UP"))
			return
		}
		http.Error(w, "bad", http.StatusInternalServerError)
	}))
	defer srv.Close()
	env := &checkEnv{dbConns: map[string]dbutil.Conn{}}
	okSpec := CheckSpec{
		ID: "http-1", Type: CheckHTTP, IntervalS: 10, TimeoutS: 2,
		Params: json.RawMessage(fmt.Sprintf(`{"url":"%s/health","expect_status":200,"expect_body":"UP"}`, srv.URL)),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if out := env.Execute(ctx, okSpec); out.Failed || out.Degraded || out.Error != "" {
		t.Fatalf("健康检查应通过: %+v", out)
	}
	badBody := CheckSpec{
		ID: "http-2", Type: CheckHTTP, IntervalS: 10, TimeoutS: 2,
		Params: json.RawMessage(fmt.Sprintf(`{"url":"%s/health","expect_status":200,"expect_body":"DOWN"}`, srv.URL)),
	}
	if out := env.Execute(ctx, badBody); !out.Failed {
		t.Fatalf("关键字不匹配应失败: %+v", out)
	}
	badStatus := CheckSpec{
		ID: "http-3", Type: CheckHTTP, IntervalS: 10, TimeoutS: 2,
		Params: json.RawMessage(fmt.Sprintf(`{"url":"%s/err","expect_status":200}`, srv.URL)),
	}
	if out := env.Execute(ctx, badStatus); !out.Failed {
		t.Fatalf("状态码不匹配应失败: %+v", out)
	}
}

func TestProcessCheckPort(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	env := &checkEnv{dbConns: map[string]dbutil.Conn{}}
	spec := CheckSpec{
		ID: "proc-1", Type: CheckProcess, IntervalS: 10, TimeoutS: 2,
		Params: json.RawMessage(fmt.Sprintf(`{"port":%d}`, port)),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if out := env.Execute(ctx, spec); out.Failed {
		t.Fatalf("端口命中时进程检查应成功: %+v", out)
	}
	spec.Params = json.RawMessage(`{"match":"definitely-not-exist-process-xyz"}`)
	if out := env.Execute(ctx, spec); !out.Failed {
		t.Fatalf("进程不存在时应失败: %+v", out)
	}
}

func TestDBCheckUnknownConn(t *testing.T) {
	env := &checkEnv{dbConns: map[string]dbutil.Conn{}}
	spec := CheckSpec{
		ID: "db-1", Type: CheckDB, IntervalS: 10, TimeoutS: 2,
		Params: json.RawMessage(`{"conn":"mysql-order"}`),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if out := env.Execute(ctx, spec); !out.Failed {
		t.Fatalf("未知数据库连接应失败: %+v", out)
	}
}
