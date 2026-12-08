package test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xianbo-deep/Fuse/core"
	"github.com/xianbo-deep/Fuse/httpx"
	"github.com/xianbo-deep/Fuse/ssex"
)

const sseTestTimeout = 5 * time.Second

// sseServer 启动一个挂载 /events 的 SSE 测试服务器，并返回 server 与取消函数。
// 保留这一个工厂，因为它被几乎所有测试复用，且屏蔽了 Engine 的样板代码。
func sseServer(t testing.TB, handler ssex.SSEHandlerFunc, opts ...ssex.Option) *httptest.Server {
	t.Helper()
	engine := httpx.New()
	opts = append([]ssex.Option{ssex.WithPingInterval(0)}, opts...)
	engine.GET("/events", ssex.Upgrade(handler, opts...))
	server := httptest.NewServer(engine)
	t.Cleanup(server.Close)
	return server
}

// openSSE 发起SSE请求
func openSSE(t testing.TB, server *httptest.Server, header http.Header, ctx context.Context) *http.Response {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, sseTestTimeout)
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		req.Header[k] = v
	}
	req.Header.Set("Accept", "text/event-stream")
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("got HTTP status %d; want %d", resp.StatusCode, http.StatusOK)
	}
	return resp
}

// readFrame 读取一个完整的 SSE 帧
func readFrame(t testing.TB, r *bufio.Reader) string {
	t.Helper()
	var b strings.Builder
	for {
		line, err := r.ReadString('\n')
		b.WriteString(line)
		if err != nil {
			t.Fatalf("read frame: %v,partial = %q", err, line)
		}
		if line == "\n" {
			return b.String()
		}
	}
}

// 测试请求头
func TestSSEHeaders(t *testing.T) {
	server := sseServer(t, func(_ core.Ctx, s *ssex.Stream) error {
		return s.Send("", "hello")
	})
	resp := openSSE(t, server, nil, context.Background())
	ct, params, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || ct != "text/event-stream" || params["charset"] != "utf-8" {
		t.Fatalf("Content-Type = %q", resp.Header.Get("Content-Type"))
	}
	// SSE不需要缓存
	if got := resp.Header.Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("Cache-Control = %q, want no-cache", got)
	}
	if got := readFrame(t, bufio.NewReader(resp.Body)); got != "data: hello\n\n" {
		t.Fatalf("frame = %q", got)
	}
}

// 测试事件是否逐条发送
func TestSSEStream(t *testing.T) {
	for _, tc := range []struct {
		name string
		data []string
		gate bool // 防止忘记flush 让handler卡住不结束
	}{
		{"single_event", []string{"one"}, false},
		{"multiple_events", []string{"one", "two"}, false},
		{"flush_before_handler_returns", []string{"one"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			release := make(chan struct{})
			server := sseServer(t, func(_ core.Ctx, s *ssex.Stream) error {
				for _, d := range tc.data {
					if err := s.Send("message", d); err != nil {
						return err
					}
				}
				if tc.gate {
					select {
					case <-release:
					case <-s.Done():
					}
				}
				return nil
			})
			resp := openSSE(t, server, nil, context.Background())
			r := bufio.NewReader(resp.Body)
			for _, d := range tc.data {
				if got := readFrame(t, r); got != "event: message\ndata: "+d+"\n\n" {
					t.Fatalf("got %q, want %q", got, d)
				}
			}
			close(release)
			if extra, err := io.ReadAll(r); err != nil || len(extra) != 0 {
				t.Fatalf("after final frame: %q, err = %v", extra, err)
			}
		})
	}
}

// 测试信息格式
func TestSSEEventFormat(t *testing.T) {
	for _, tc := range []struct {
		name    string
		event   ssex.Event
		want    string
		wantErr error
		badJSON bool
	}{
		{name: "data_only", event: ssex.Event{Data: "hello"}, want: "data: hello\n\n"},
		{name: "named_event", event: ssex.Event{Name: "update", Data: "hello"}, want: "event: update\ndata: hello\n\n"},
		{name: "event_id", event: ssex.Event{ID: "42", Data: "hello"}, want: "id: 42\ndata: hello\n\n"},
		{name: "retry", event: ssex.Event{Retry: 1500 * time.Millisecond, Data: "hello"}, want: "retry: 1500\ndata: hello\n\n"},
		{name: "full_event", event: ssex.Event{ID: "7", Name: "update", Retry: time.Second, Data: "hello"}, want: "id: 7\nevent: update\nretry: 1000\ndata: hello\n\n"},
		{name: "json_data", event: ssex.Event{Data: map[string]string{"status": "ok"}}, want: "data: {\"status\":\"ok\"}\n\n"},
		{name: "multiline_data", event: ssex.Event{Data: "one\r\ntwo\rthree\n"}, want: "data: one\ndata: two\ndata: three\ndata: \n\n"},
		{name: "empty_data", event: ssex.Event{Data: ""}, want: "data: \n\n"},
		{name: "invalid_event_name", event: ssex.Event{Name: "bad\nname"}, wantErr: ssex.ErrInvalidEventName},
		{name: "invalid_event_id", event: ssex.Event{ID: "bad\x00id"}, wantErr: ssex.ErrInvalidEventID},
		{name: "invalid_retry", event: ssex.Event{Retry: -time.Second}, wantErr: ssex.ErrInvalidRetry},
		{name: "invalid_json", event: ssex.Event{Data: make(chan int)}, badJSON: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := make(chan error, 1)
			server := sseServer(t, func(_ core.Ctx, stream *ssex.Stream) error {
				result <- stream.SendEvent(tc.event)
				return nil
			})

			resp := openSSE(t, server, nil, context.Background())
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			sendErr := <-result
			if tc.badJSON {
				var unsupported *json.UnsupportedTypeError
				if !errors.As(sendErr, &unsupported) {
					t.Fatalf("SendEvent error = %v, want UnsupportedTypeError", sendErr)
				}
			} else if !errors.Is(sendErr, tc.wantErr) {
				t.Fatalf("SendEvent error = %v, want %v", sendErr, tc.wantErr)
			}
			if string(body) != tc.want {
				t.Fatalf("SendEvent = %q, want %q", body, tc.want)
			}
		})
	}
}

// SSE心跳测试
func TestSSEKeepalive(t *testing.T) {
	for _, tc := range []struct {
		name     string
		interval time.Duration
		business bool
	}{
		{"heartbeat_received", 20 * time.Millisecond, false},
		{"heartbeat_disabled", 0, false},
		{"heartbeat_and_event_interleaving", 20 * time.Millisecond, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sendBusiness := make(chan struct{})
			server := sseServer(t, func(_ core.Ctx, stream *ssex.Stream) error {
				if tc.business {
					select {
					case <-sendBusiness:
						if err := stream.Send("update", "one/two"); err != nil {
							return err
						}
					case <-stream.Done():
						return nil
					}
				}
				// 保持连接 直到客户端断联
				<-stream.Done()
				return nil
			}, ssex.WithPingInterval(tc.interval))
			ctx := context.Background()
			if tc.interval == 0 {
				disableCtx, cancel := context.WithTimeout(ctx, 120*time.Millisecond)
				defer cancel()
				resp := openSSE(t, server, nil, disableCtx)
				buf := make([]byte, 1)
				n, err := resp.Body.Read(buf)
				if n != 0 || !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("")
				}
				return
			}
			resp := openSSE(t, server, nil, ctx)
			r := bufio.NewReader(resp.Body)
			if got := readFrame(t, r); got != ":ping\n\n" {
				t.Fatalf("frame = %q", got)
			}
			if tc.business {
				close(sendBusiness)
				for {
					frame := readFrame(t, r)
					if frame == ":ping\n\n" {
						continue
					}
					if frame != "event: update\ndata: one/two\n\n" {
						t.Fatalf("got %q, want %q", frame, "event: update\ndata: one/two\n\n")
					}
					break
				}
			}
		})
	}
}

// SSE断联
func TestSSEDisconnect(t *testing.T) {
	cancelled := make(chan error, 1)
	exited := make(chan struct{})
	server := sseServer(t, func(c core.Ctx, stream *ssex.Stream) error {
		defer close(exited)
		if err := stream.Send("", "connected"); err != nil {
			return err
		}
		<-c.Context().Done() // 等请求 context 取消
		<-stream.Done()      // 等 Stream 的 context 取消
		cancelled <- c.Context().Err()
		return nil
	})
	resp := openSSE(t, server, nil, context.Background())
	if got := readFrame(t, bufio.NewReader(resp.Body)); got != "data: connected\n\n" {
		t.Fatalf("got %q, want %q", got, "data: connected\n\n")
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-cancelled; !errors.Is(err, context.Canceled) { // 等 handler 报告 ctx 错误
		t.Fatalf("stream context error = %v", err)
	}

	<-exited
}

// SSE重连
func TestSSEReconnect(t *testing.T) {
	server := sseServer(t, func(_ core.Ctx, s *ssex.Stream) error {
		if id := s.LastEventID(); id != "" {
			return s.Send("", "resumed after "+id)
		}
		return s.SendEvent(ssex.Event{ID: "42", Data: "first"})
	})
	first := openSSE(t, server, nil, context.Background())
	if got := readFrame(t, bufio.NewReader(first.Body)); got != "id: 42\ndata: first\n\n" {
		t.Fatalf("frame = %q", got)
	}
	if err := first.Body.Close(); err != nil {
		t.Fatal(err)
	}
	next := openSSE(t, server, http.Header{"Last-Event-Id": {"42"}}, context.Background())
	if got := readFrame(t, bufio.NewReader(next.Body)); got != "data: resumed after 42\n\n" {
		t.Fatalf("frame = %q", got)
	}
}

// 并发测试
func TestSSEConcurrency(t *testing.T) {
	// 一个连接 服务端并发输出数据给客户端
	t.Run("councurrent_send_on_same_stream", func(t *testing.T) {
		const count = 32
		result := make(chan error, count)
		server := sseServer(t, func(_ core.Ctx, s *ssex.Stream) error {
			var wg sync.WaitGroup
			for i := range count {
				wg.Go(func() {
					result <- s.Send("item", fmt.Sprintf("item-%d\nend-%d", i, i))
				})
			}
			wg.Wait()
			return nil
		})
		resp := openSSE(t, server, nil, context.Background())
		r := bufio.NewReader(resp.Body)
		want := make(map[string]bool, count)
		for i := range count {
			want[fmt.Sprintf("event: item\ndata: item-%d\ndata: end-%d\n\n", i, i)] = true
		}
		for range count {
			frame := readFrame(t, r)
			if !want[frame] {
				t.Fatalf("unexpected event: %q", frame)
			}
			delete(want, frame)
			if err := <-result; err != nil {
				t.Fatal(err)
			}
		}
		if extra, err := io.ReadAll(r); err != nil || len(extra) != 0 {
			t.Fatalf("after final frame: %q, err = %v", extra, err)
		}
	})

	// 多个连接同时建立 服务端返回请求头的last event id
	t.Run("multiple_concurrent_streams", func(t *testing.T) {
		const count = 8
		release := make(chan struct{})
		server := sseServer(t, func(_ core.Ctx, s *ssex.Stream) error {
			id := s.LastEventID()
			select {
			case <-release:
				return s.Send("", id)
			case <-s.Done():
				return nil
			}
		})

		ctx := context.Background()
		streams := make([]*http.Response, count)
		for i := range streams {
			streams[i] = openSSE(t, server, http.Header{"Last-Event-Id": {fmt.Sprint(i)}}, ctx)
		}
		close(release)
		result := make(chan error, count)
		for i, resp := range streams {
			go func() {
				got, err := io.ReadAll(resp.Body)
				if err == nil && string(got) != fmt.Sprintf("data: %d\n\n", i) {
					err = fmt.Errorf("client %d got %q", i, got)
				}
				result <- err

			}()
		}
		for range count {
			if err := <-result; err != nil {
				t.Fatal(err)
			}
		}
	})

	// 一个连接 关闭和发送同时进行
	t.Run("close_during_send", func(t *testing.T) {
		result := make(chan error, 1)
		server := sseServer(t, func(_ core.Ctx, s *ssex.Stream) error {
			start := make(chan struct{})
			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				result <- s.Send("", "racing")
			}()
			go func() {
				defer wg.Done()
				<-start
				s.Close()
			}()
			close(start)
			wg.Wait()
			return nil
		})
		resp := openSSE(t, server, nil, context.Background())
		got, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		sendErr := <-result
		// 只接受两种结果
		switch {
		// send 获胜 数据完整到达
		case sendErr == nil && string(got) == "data: racing\n\n":
		// close获胜
		case errors.Is(sendErr, ssex.ErrStreamClosed) && len(got) == 0:
		default:
			t.Fatalf("body = %q, Send error = %v", got, sendErr)
		}
	})
}

// 不同消息大小
func BenchmarkSSEStream(b *testing.B) {
	for _, size := range []int{64, 1 << 10, 4 << 10, 64 << 10} {
		b.Run(fmt.Sprintf("bytes=%d", size), func(b *testing.B) {
			send := make(chan struct{})
			text := strings.Repeat("x", size)
			event := ssex.Event{Data: text}
			want := []byte("data: " + text + "\n\n")
			server := sseServer(b, func(_ core.Ctx, s *ssex.Stream) error {
				for {
					select {
					case <-send:
						if err := s.SendEvent(event); err != nil {
							return err
						}
					case <-s.Done():
						return nil
					}
				}
			})
			resp := openSSE(b, server, nil, context.Background())
			r := bufio.NewReader(resp.Body)
			b.SetBytes(int64(len(want)))
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				send <- struct{}{}
				if got := readFrame(b, r); got != string(want) {
					b.Fatalf("frame = %q", got)
				}
			}
			b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "events/s")
		})
	}
}

// 不同并发连接数
func BenchmarkSSEConcurrentStream(b *testing.B) {
	for _, count := range []int{1, 10, 100, 1000} {
		b.Run(fmt.Sprintf("clients=%d", count), func(b *testing.B) {
			start := make(chan struct{})
			text := strings.Repeat("x", 1<<10)
			event := ssex.Event{Data: text}
			want := []byte("data: " + text + "\n\n")
			server := sseServer(b, func(_ core.Ctx, s *ssex.Stream) error {
				select {
				case <-start:
				case <-s.Done():
					return nil
				}
				for s.Context().Err() == nil {
					if err := s.SendEvent(event); err != nil {
						return err
					}
				}
				return nil
			}, ssex.WithWriteTimeout(0))

			var wg sync.WaitGroup
			readErrors := make([]error, count)

			for i := range count {
				// 把 b.N 条事件均分，余数分给前几个客户端。
				n := b.N / count
				if i < b.N%count {
					n++
				}
				ctx, cancel := context.WithCancel(b.Context())
				b.Cleanup(cancel)
				resp := openSSE(b, server, nil, ctx)
				buf := make([]byte, len(want))
				wg.Go(func() {
					defer cancel()
					<-start
					for range n {
						if _, err := io.ReadFull(resp.Body, buf); err != nil {
							readErrors[i] = err
							return
						}
						if !bytes.Equal(buf, want) {
							readErrors[i] = fmt.Errorf("unexpected SSE frame: %q", buf)
							return
						}
					}
				})
			}

			b.SetBytes(int64(len(text)))
			b.ReportAllocs()
			b.ResetTimer()
			close(start)
			wg.Wait()
			b.StopTimer()

			for i, err := range readErrors {
				if err != nil {
					b.Fatalf("client %d: %v", i, err)
				}
			}
			b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "events/s")
		})
	}
}

// 不同事件类型
func BenchmarkSSEEventType(b *testing.B) {
	for _, tc := range []struct {
		name  string
		event ssex.Event
		want  string
	}{
		{"text", ssex.Event{Data: "hello"}, "data: hello\n\n"},
		{"json", ssex.Event{Data: map[string]string{"message": "hello"}}, "data: {\"message\":\"hello\"}\n\n"},
		{"multiline", ssex.Event{Data: "hello\nworld"}, "data: hello\ndata: world\n\n"},
		{"full_event", ssex.Event{ID: "42", Name: "update", Retry: time.Second, Data: "hello"}, "id: 42\nevent: update\nretry: 1000\ndata: hello\n\n"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			start := make(chan struct{})
			server := sseServer(b, func(_ core.Ctx, s *ssex.Stream) error {
				for {
					select {
					case <-start:
						if err := s.SendEvent(tc.event); err != nil {
							return err
						}
					case <-s.Done():
						return nil
					}
				}
			})
			resp := openSSE(b, server, nil, context.Background())
			r := bufio.NewReader(resp.Body)
			b.SetBytes(int64(len(tc.want)))
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				start <- struct{}{}
				if got := readFrame(b, r); got != tc.want {
					b.Fatalf("frame = %q", got)
				}
			}
			b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "events/s")
		})
	}
}

// 连接建立、首条事件、断连清理耗时
func BenchmarkSSEConnect(b *testing.B) {
	event := ssex.Event{ID: "42", Name: "update", Retry: time.Second, Data: "ready"}
	want := []byte("id: 42\nevent: update\nretry: 1000\ndata: ready\n\n")
	exited := make(chan struct{}, 1)
	server := sseServer(b, func(_ core.Ctx, s *ssex.Stream) error {
		defer func() { exited <- struct{}{} }()
		if err := s.SendEvent(event); err != nil {
			return err
		}
		<-s.Done()
		return nil
	})

	b.SetBytes(int64(len(want)))
	b.ReportAllocs()
	for b.Loop() {
		ctx, cancel := context.WithCancel(context.Background())
		resp := openSSE(b, server, nil, ctx)
		r := bufio.NewReader(resp.Body)
		if got := readFrame(b, r); got != string(want) {
			b.Fatalf("frame = %q", got)
		}
		cancel()
		if err := resp.Body.Close(); err != nil {
			b.Fatal(err)
		}
		// 等handler退出
		select {
		case <-exited:
		case <-time.After(sseTestTimeout):
			b.Fatal("handler did not exit after disconnect")
		}
	}
	b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "connections/s")

}
