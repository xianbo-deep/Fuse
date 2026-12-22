package test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/xianbo-deep/Fuse/core"
	"github.com/xianbo-deep/Fuse/fuse"
	"github.com/xianbo-deep/Fuse/httpx"
	"github.com/xianbo-deep/Fuse/mux"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

type protocolBenchConn struct {
	net.Conn
	closed bool
	input  bytes.Reader
}

func (c *protocolBenchConn) Read(p []byte) (int, error) {
	return c.input.Read(p)
}

func (*protocolBenchConn) SetReadDeadline(time.Time) error {
	return nil
}

func (c *protocolBenchConn) Close() error {
	c.closed = true
	return nil
}

func (*protocolBenchConn) RemoteAddr() net.Addr {
	return &net.TCPAddr{}
}

// 单个连接做协议识别的开销
func BenchmarkProtocol(b *testing.B) {
	for _, tc := range []struct {
		name  string
		input string
	}{
		{"http1", "GET /ping HTTP/1.1\r\nHost: localhost\r\n\r\n"},
		{"http2", "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			m := mux.NewMultiplexer(&net.TCPAddr{}, time.Second)
			http1 := m.Match(mux.IsHTTP1)
			http2 := m.Match(mux.IsHTTP2)

			dst := http1
			if tc.name == "http2" {
				dst = http2
			}
			conn := &protocolBenchConn{}
			payload := []byte(tc.input)

			b.ReportAllocs()
			for b.Loop() {
				conn.input.Reset(payload)
				m.Serve(conn)

				accepted, err := dst.Accept()
				if err != nil {
					b.Fatal(err)
				}
				_ = accepted.Close()
			}
		})
	}
}

// Fuse端口性能测试
func BenchmarkFuseSharedPort(b *testing.B) {
	const addr = "127.0.0.1:18082"
	cfg := core.DefaultConfig()
	cfg.DisableDefaultMiddleware = true
	app := fuse.Default(cfg)
	app.HTTP().GET("/ping", func(c core.Ctx) core.Result {
		c.(*httpx.Ctx).String(http.StatusOK, "pong")
		return core.Result{}
	})
	healthpb.RegisterHealthServer(app.GRPC().Server(), health.NewServer())
	go app.Run(addr)

	conn, err := grpc.NewClient(
		"passthrough:///"+addr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		b.Fatal(err)
	}
	defer conn.Close()

	grpcClient := healthpb.NewHealthClient(conn)
	healthReq := &healthpb.HealthCheckRequest{}
	httpClient := &http.Client{
		Transport: &http.Transport{},
		Timeout:   5 * time.Second,
	}
	defer httpClient.CloseIdleConnections()

	// 等待Fuse启动并预热连接
	readyCtx, cancelReady := context.WithTimeout(b.Context(), 5*time.Second)
	resp, err := grpcClient.Check(readyCtx, healthReq, grpc.WaitForReady(true))
	cancelReady()
	if err != nil || resp.GetStatus() != healthpb.HealthCheckResponse_SERVING {
		b.Fatalf("gRPC warmup: status=%v, err=%v", resp.GetStatus(), err)
	}

	ping := func() error {
		resp, err := httpClient.Get("http://" + addr + "/ping")
		if err != nil {
			b.Fatal(err)
		}
		defer resp.Body.Close()

		body, err := io.ReadAll(resp.Body)
		if err != nil {
			b.Fatal(err)
		}
		if resp.ProtoMajor != 1 || resp.StatusCode != http.StatusOK || string(body) != "pong" {
			return fmt.Errorf("HTTP got %s, status=%d, body=%q", resp.Proto, resp.StatusCode, body)
		}
		return nil
	}
	if err := ping(); err != nil {
		b.Fatal(err)
	}
	startRPC := make(chan struct{})
	rpcResult := make(chan error, 1)
	defer close(startRPC)

	go func() {
		for range startRPC {
			ctx, cancel := context.WithTimeout(b.Context(), 5*time.Second)
			resp, err := grpcClient.Check(ctx, healthReq)
			cancel()
			if err == nil && resp.GetStatus() != healthpb.HealthCheckResponse_SERVING {
				err = fmt.Errorf("gRPC health status=%s", resp.GetStatus())
			}
			rpcResult <- err
		}
	}()

	b.ReportAllocs()
	for b.Loop() {
		startRPC <- struct{}{}
		httpErr := ping()
		grpcErr := <-rpcResult
		if httpErr != nil || grpcErr != nil {
			b.Fatalf("HTTP error=%v, gRPC error=%v", httpErr, grpcErr)
		}
	}

	rate := float64(b.N) / b.Elapsed().Seconds()
	b.ReportMetric(rate, "http-req/s")
	b.ReportMetric(rate, "grpc-rpc/s")
}

// 测试连接是否能分发给HTTP1驱动
func TestProtocolHTTP1(t *testing.T) {
	input := "GET /ping HTTP/1.1\r\nHost: localhost\r\n\r\n"
	payload := []byte(input)

	m := mux.NewMultiplexer(&net.TCPAddr{}, time.Second)
	http1 := m.Match(mux.IsHTTP1)
	defer http1.Close()

	conn := &protocolBenchConn{}
	conn.input.Reset(payload)

	m.Serve(conn)
	accepted, err := http1.Accept()
	if err != nil {
		t.Fatal(err)
	}
	_ = accepted.Close()
}

// 测试连接是否能分发给HTTP2驱动
func TestProtocolHTTP2(t *testing.T) {
	input := "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"
	payload := []byte(input)

	m := mux.NewMultiplexer(&net.TCPAddr{}, time.Second)
	http2 := m.Match(mux.IsHTTP2)
	defer http2.Close()

	conn := &protocolBenchConn{}
	conn.input.Reset(payload)

	m.Serve(conn)
	accepted, err := http2.Accept()
	if err != nil {
		t.Fatal(err)
	}
	_ = accepted.Close()

}

// 遇到不认识的协议
func TestProtocolUnmatch(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input string
	}{
		{"TLS", "\x16\x03\x01\x00\x00"},
		{"SSH", "SSH-2.0-OpenSSH\r\n"},
		{"Empty", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := mux.NewMultiplexer(&net.TCPAddr{}, time.Second)
			m.Match(mux.IsHTTP1)
			m.Match(mux.IsHTTP2)

			conn := &protocolBenchConn{}
			conn.input.Reset([]byte(tc.input))
			m.Serve(conn)

			if !conn.closed {
				t.Fatal("unmatched connection was not closed")
			}

		})
	}
}

func TestProtocolReplay(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input string
	}{
		{"http1", "GET /ping HTTP/1.1\r\nHost: localhost\r\n\r\n"},
		{"http2", "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := mux.NewMultiplexer(&net.TCPAddr{}, time.Second)
			http1 := m.Match(mux.IsHTTP1)
			http2 := m.Match(mux.IsHTTP2)
			defer http1.Close()
			defer http2.Close()

			conn := &protocolBenchConn{}
			raw := []byte(tc.input)
			conn.input.Reset(raw)
			m.Serve(conn)

			dst := http1
			if tc.name == "http2" {
				dst = http2
			}

			accepted, err := dst.Accept()
			if err != nil {
				t.Fatal(err)
			}
			defer accepted.Close()

			got, err := io.ReadAll(accepted)
			if err != nil {
				t.Fatalf("read all: %v", err)
			}
			if !bytes.Equal(got, raw) {
				t.Fatalf("downstream got %q, want %q", got, tc.input)
			}

		})
	}
}

func TestProtocolFragmentedPreface(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input []string
		want  string
	}{
		{"http1", []string{"GET /ping ", "HTTP/1.1\r\n", "Host: localhost\r\n\r\n"}, "GET /ping HTTP/1.1\r\nHost: localhost\r\n\r\n"},
		{"http2", []string{"PRI * ", "HTTP/2.0\r\n\r\n", "SM\r\n\r\n"}, "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"},
	} {
		m := mux.NewMultiplexer(&net.TCPAddr{}, time.Second)
		http1 := m.Match(mux.IsHTTP1)
		http2 := m.Match(mux.IsHTTP2)
		defer http1.Close()
		defer http2.Close()

		// 返回两个连接 连接之间可互相写 互相读
		server, client := net.Pipe()
		defer server.Close()
		defer client.Close()

		dst := http1
		if tc.name == "http2" {
			dst = http2
		}

		go func() {
			defer client.Close()
			for _, part := range tc.input {
				if _, err := io.WriteString(client, part); err != nil {
					return
				}
			}
		}()

		m.Serve(server)
		accepted := make(chan net.Conn, 1)
		go func() {
			conn, _ := dst.Accept()
			accepted <- conn
		}()

		select {
		case conn := <-accepted:
			defer conn.Close()
			got := make([]byte, len(tc.want))
			if _, err := io.ReadFull(conn, got); err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Fatalf("got %q, want %q", string(got), tc.want)
			}
		case <-time.After(time.Second):
			t.Fatalf("fragmented preface did not reach the %s listener ", tc.name)
		}
	}

}

// 测试协议分发后是否能获取响应
func TestFuseSharedPort(t *testing.T) {
	const addr = "127.0.0.1:18081"

	cfg := core.DefaultConfig()
	cfg.DisableDefaultMiddleware = true
	app := fuse.Default(cfg)
	app.HTTP().GET("/ping", func(c core.Ctx) core.Result {
		c.(*httpx.Ctx).String(http.StatusOK, "pong")
		return core.Result{}
	})

	healthServer := health.NewServer()
	healthServer.SetServingStatus("", healthpb.HealthCheckResponse_SERVING)
	healthpb.RegisterHealthServer(app.GRPC().Server(), healthServer)

	go app.Run(addr)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	// 发起真实 gRPC 请求，等 Fuse 就绪。
	conn, err := grpc.NewClient(
		"passthrough:///"+addr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	result, err := healthpb.NewHealthClient(conn).Check(
		ctx,
		&healthpb.HealthCheckRequest{},
		grpc.WaitForReady(true),
	)
	if err != nil {
		t.Fatalf("gRPC Check: %v", err)
	}
	if result.GetStatus() != healthpb.HealthCheckResponse_SERVING {
		t.Fatalf("gRPC health status = %s, want SERVING", result.GetStatus())
	}
	// 用同一个端口发 HTTP/1.1 请求。
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/ping", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}

	if resp.Proto != "HTTP/1.1" || resp.StatusCode != http.StatusOK || string(body) != "pong" {
		t.Fatalf("got %s status=%d body=%q, want HTTP/1.1 200 pong",
			resp.Proto, resp.StatusCode, body)
	}
}
