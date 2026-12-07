package test

import (
	"bytes"
	"errors"
	"fmt"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/xianbo-deep/Fuse/core"
	"github.com/xianbo-deep/Fuse/fuse"
	"github.com/xianbo-deep/Fuse/wsx"
)

// 测试是否能正常握手
func TestWebsocketEcho(t *testing.T) {
	cfg := core.DefaultConfig()
	f := fuse.Default(cfg)
	f.HTTP().GET("/ws", wsx.Upgrade(func(c *wsx.WsContext) error {
		c.Send(c.Data)
		return nil
	}))

	server := httptest.NewServer(f.HTTP())
	defer server.Close()

	url := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws"
	dialer := websocket.Dialer{HandshakeTimeout: 5 * time.Second}
	conn, _, err := dialer.Dial(url, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	deadline := time.Now().Add(3 * time.Second)
	if err := conn.SetReadDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	if err := conn.SetWriteDeadline(deadline); err != nil {
		t.Fatal(err)
	}

	if err := conn.WriteMessage(websocket.TextMessage, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	kind, data, err := conn.ReadMessage()
	if err != nil {
		t.Fatal(err)
	}
	if kind != websocket.TextMessage || string(data) != "hello" {
		t.Fatalf("got type %d and payload %q, want text %q", kind, data, "hello")
	}
}

// 测试websocket广播
func TestWebsocketBroadcast(t *testing.T) {
	const clientsCount = 10
	clients := make([]*websocket.Conn, 0, clientsCount)

	cfg := core.DefaultConfig()
	cfg.DisableDefaultMiddleware = true
	f := fuse.Default(cfg)

	hub := wsx.NewHub()

	f.HTTP().GET("/ws", wsx.Upgrade(func(c *wsx.WsContext) error {
		return nil
	}, wsx.WithHub(hub)))

	server := httptest.NewServer(f.HTTP())
	defer server.Close()
	url := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws"

	for i := 0; i < clientsCount; i++ {
		dialer := websocket.Dialer{
			HandshakeTimeout: 5 * time.Second,
		}

		conn, _, err := dialer.Dial(url, nil)
		if err != nil {
			t.Fatal(err)
		}

		t.Cleanup(func() {
			_ = conn.Close()
		})

		clients = append(clients, conn)
	}

	// 等待服务端完成 Client 注册
	deadline := time.Now().Add(3 * time.Second)

	for hub.Count() != clientsCount {
		if time.Now().After(deadline) {
			t.Fatalf(
				"expected %d clients, got %d",
				clientsCount,
				hub.Count(),
			)
		}

		time.Sleep(10 * time.Millisecond)
	}
	message := []byte("hello everyone")
	hub.Broadcast(message)

	for i, conn := range clients {
		if err := conn.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
			t.Fatal(err)
		}

		msgType, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("client %d read failed: %v", i, err)
		}

		if msgType != websocket.TextMessage {
			t.Fatalf(
				"client %d unexpected message type: %d",
				i,
				msgType,
			)
		}

		if string(data) != string(message) {
			t.Fatalf(
				"client %d expected %q, got %q",
				i,
				message,
				data,
			)
		}
	}
}

// 测试Websocket广播到组
func TestWebsocketGroupBroadCast(t *testing.T) {
	const (
		groupsCount     = 5
		clientsCount    = 10
		clientsPerGroup = clientsCount / groupsCount
	)

	cfg := core.DefaultConfig()
	cfg.DisableDefaultMiddleware = true
	f := fuse.Default(cfg)
	hub := wsx.NewHub()
	f.HTTP().GET("/ws", wsx.Upgrade(func(c *wsx.WsContext) error {
		msg := string(c.Data)
		switch {
		case strings.HasPrefix(msg, "join:"):
			group := strings.TrimPrefix(msg, "join:")
			if err := c.Join(group); err != nil {
				return err
			}
			return c.Send([]byte("joined:" + group))

		case strings.HasPrefix(msg, "leave:"):
			group := strings.TrimPrefix(msg, "leave:")
			if err := c.Leave(group); err != nil {
				return err
			}
			return c.Send([]byte("left:" + group))

		case msg == "barrier":
			return c.Send([]byte("barrier-ok"))
		}

		return nil
	}, wsx.WithHub(hub)))
	server := httptest.NewServer(f.HTTP())
	defer server.Close()
	url := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws"

	// 存放连接
	groups := make([][]*websocket.Conn, groupsCount)

	// 创建连接
	dial := func() *websocket.Conn {
		t.Helper()

		dialer := websocket.Dialer{
			HandshakeTimeout: 5 * time.Second,
		}

		conn, _, err := dialer.Dial(url, nil)
		if err != nil {
			t.Fatal(err)
		}

		// 注册到父测试，避免子测试结束时提前断连
		t.Cleanup(func() {
			_ = conn.Close()
		})

		return conn
	}

	// 发送数据
	send := func(conn *websocket.Conn, msg string) {
		t.Helper()

		_ = conn.SetWriteDeadline(time.Now().Add(3 * time.Second))

		if err := conn.WriteMessage(
			websocket.TextMessage,
			[]byte(msg),
		); err != nil {
			t.Fatal(err)
		}
	}

	// 接收数据
	receive := func(conn *websocket.Conn, expected string) {
		t.Helper()

		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))

		_, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatal(err)
		}

		if string(data) != expected {
			t.Fatalf(
				"expected %q, got %q",
				expected, data,
			)
		}
	}

	t.Run("join_group", func(t *testing.T) {
		for i := 0; i < groupsCount; i++ {
			group := strconv.Itoa(i)
			for j := 0; j < clientsPerGroup; j++ {
				conn := dial()

				send(conn, "join:"+group)
				receive(conn, "joined:"+group)

				groups[i] = append(groups[i], conn)
			}
			if got := hub.GroupCount(group); got != clientsPerGroup {
				t.Fatalf(
					"group %s: expected %d, got %d",
					group, clientsPerGroup, got,
				)
			}
		}
		if got := hub.Count(); got != clientsCount {
			t.Fatalf("expected %d clients, got %d",
				clientsCount, got)
		}
	})

	t.Run("broadcast_reaches_only_group_members", func(t *testing.T) {
		for i := 0; i < groupsCount; i++ {
			group := strconv.Itoa(i)
			msg := "broadcast:" + group
			// 向特定组广播
			hub.BroadcastToGroup(group, []byte(msg))

			// 发送barrier验证其它组
			for _, members := range groups {
				for _, conn := range members {
					send(conn, "barrier")
				}
			}

			for j, members := range groups {
				for _, conn := range members {
					if i == j {
						receive(conn, msg)
					}
					receive(conn, "barrier-ok")
				}
			}
		}
	})

	t.Run("leaving_client_stops_receiving", func(t *testing.T) {
		for i, members := range groups {
			group := strconv.Itoa(i)
			leaving := members[0]
			remaining := members[1:]

			// 离组
			send(leaving, "leave:"+group)
			receive(leaving, "left:"+group)

			// 检查组成员数量
			if got, want := hub.GroupCount(group), len(remaining); got != want {
				t.Fatalf(
					"group %s: expected %d members, got %d",
					group, want, got,
				)
			}

			// 向当前组广播
			message := "after-leave:" + group
			hub.BroadcastToGroup(group, []byte(message))

			// 已离组客户端不应该收到广播
			send(leaving, "barrier")
			receive(leaving, "barrier-ok")

			// 仍在组内的客户端应该收到广播
			for _, conn := range remaining {
				send(conn, "barrier")
				receive(conn, message)
				receive(conn, "barrier-ok")
			}
		}
	})

	t.Run("disconnect_removes_group_membership", func(t *testing.T) {
		// 遍历每个连接 关闭他们
		for _, group := range groups {
			for _, conn := range group {
				_ = conn.Close()
			}
		}
		deadline := time.Now().Add(3 * time.Second)

		// 检测Hub是否还有存活的连接
		for hub.Count() != 0 {
			if time.Now().After(deadline) {
				t.Fatalf(
					"hub still has %d clients",
					hub.Count(),
				)
			}
			time.Sleep(10 * time.Millisecond)
		}

		// 检测每个group是否还有存活的连接
		for i := 0; i < groupsCount; i++ {
			group := strconv.Itoa(i)
			if got := hub.GroupCount(group); got != 0 {
				t.Fatalf(
					"group %s still has %d members",
					group, got,
				)
			}
		}
	})

}

// 测试心跳
func TestWebsocketHeartbeat(t *testing.T) {
	const pingInterval = 100 * time.Millisecond
	const waitTimeout = 600 * time.Millisecond

	cfg := core.DefaultConfig()
	cfg.DisableDefaultMiddleware = true
	app := fuse.Default(cfg)
	app.HTTP().GET("/ws", wsx.Upgrade(func(c *wsx.WsContext) error {
		return c.Send(c.Data)
	}, wsx.WithPingInterval(pingInterval), wsx.WithWaitTimeout(waitTimeout)))

	server := httptest.NewServer(app.HTTP())
	defer server.Close()

	url := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws"
	dial := func(t *testing.T) *websocket.Conn {
		t.Helper()
		dialer := websocket.Dialer{HandshakeTimeout: 5 * time.Second}
		conn, _, err := dialer.Dial(url, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		deadline := time.Now().Add(3 * time.Second)
		if err := conn.SetReadDeadline(deadline); err != nil {
			t.Fatal(err)
		}
		if err := conn.SetWriteDeadline(deadline); err != nil {
			t.Fatal(err)
		}
		return conn
	}

	// ping pong 保活
	t.Run("echo_after_ping_pong", func(t *testing.T) {
		conn := dial(t)
		replyPong := conn.PingHandler()
		// 第一次收到ping的时间
		var firstPing time.Time
		sent := false

		// 收到ping后如何处理
		conn.SetPingHandler(func(data string) error {
			if err := replyPong(data); err != nil {
				return err
			}
			if firstPing.IsZero() {
				firstPing = time.Now()
			}

			if !sent && time.Since(firstPing) > pingInterval {
				sent = true
				return conn.WriteMessage(websocket.TextMessage, []byte("still alive"))
			}
			return nil
		})
		kind, msg, err := conn.ReadMessage()
		if err != nil {
			t.Fatal(err)
		}
		if !sent || kind != websocket.TextMessage || string(msg) != "still alive" {
			t.Fatalf("got type %d and payload %q, want text %q", kind, msg, "still alive")
		}
	})

	// 多轮 ping pong 保活
	t.Run("multiple_ping_pongs_keep_connection_alive", func(t *testing.T) {
		conn := dial(t)
		if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
			t.Fatal(err)
		}
		const pingpongCount = 10
		var pingCount atomic.Int32
		replyPong := conn.PingHandler()
		conn.SetPingHandler(func(data string) error {
			if err := replyPong(data); err != nil {
				return err
			}
			pingCount.Add(1)
			return nil
		})
		deadline := time.Now().Add(time.Duration(pingpongCount)*pingInterval + waitTimeout)
		for pingCount.Load() < pingpongCount {
			if time.Now().After(deadline) {
				t.Fatalf("only got %d pings, want >= %d", pingCount.Load(), pingpongCount)
			}
			if err := conn.WriteMessage(websocket.TextMessage, []byte("tick")); err != nil {
				t.Fatalf("write during heartbeat: %v", err)
			}
			kind, msg, err := conn.ReadMessage()
			if err != nil {
				t.Fatalf("read echo during heartbeat: %v", err)
			}
			if kind != websocket.TextMessage || string(msg) != "tick" {
				t.Fatalf("got type=%d msg=%q, want text tick", kind, msg)
			}
			// 避免忙循
			time.Sleep(pingInterval)
		}
		if got := pingCount.Load(); got < pingpongCount {
			t.Fatalf("ping count %d < %d", got, pingpongCount)
		}
	})

	// 不进行回复 看连接会不会被关闭
	t.Run("missing_pong_close_connection", func(t *testing.T) {
		conn := dial(t)
		sawPing := false
		conn.SetPingHandler(func(data string) error {
			sawPing = true
			return nil
		})
		_, _, err := conn.ReadMessage()
		if !sawPing || !websocket.IsCloseError(err, websocket.CloseAbnormalClosure, websocket.CloseNormalClosure) {
			t.Fatalf("expected server to close after a Ping without Pong, sawPing=%v, err=%v", sawPing, err)
		}
	})
}

// 慢客户端影响其它正常客户端的收发
func TestWebsocketSlowClient(t *testing.T) {
	cfg := core.DefaultConfig()
	cfg.DisableDefaultMiddleware = true
	app := fuse.Default(cfg)
	hub := wsx.NewHub()

	tracked := make(chan string, 1)

	app.HTTP().GET("/ws", wsx.Upgrade(func(c *wsx.WsContext) error {
		msg := string(c.Data)
		switch {
		case strings.HasPrefix(msg, "join:"):
			group := strings.TrimPrefix(msg, "join:")
			if err := c.Join(group); err != nil {
				return err
			}
			return c.Send([]byte("joined:" + group))
		case msg == "track":
			tracked <- c.Client.ID()
			return nil
		}
		return nil
	}, wsx.WithHub(hub)))

	server := httptest.NewServer(app.HTTP())
	defer server.Close()

	url := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws"

	// 创建连接
	dial := func(t *testing.T) *websocket.Conn {
		t.Helper()

		dialer := websocket.Dialer{
			HandshakeTimeout: 5 * time.Second,
		}

		conn, _, err := dialer.Dial(url, nil)
		if err != nil {
			t.Fatal(err)
		}

		// 注册到父测试，避免子测试结束时提前断连
		t.Cleanup(func() {
			_ = conn.Close()
		})

		return conn
	}

	// 发送数据
	send := func(conn *websocket.Conn, msg string) {
		t.Helper()

		_ = conn.SetWriteDeadline(time.Now().Add(3 * time.Second))

		if err := conn.WriteMessage(
			websocket.TextMessage,
			[]byte(msg),
		); err != nil {
			t.Fatal(err)
		}
	}

	// 接收数据
	receive := func(conn *websocket.Conn, expected string) {
		t.Helper()

		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))

		_, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatal(err)
		}

		if string(data) != expected {
			t.Fatalf(
				"expected %q, got %q",
				expected, data,
			)
		}
	}

	// 获取连接ID
	track := func(conn *websocket.Conn) string {
		t.Helper()
		send(conn, "track")
		select {
		case id := <-tracked:
			return id
		case <-time.After(3 * time.Second):
			t.Fatal("没有拿到客户端 ID")
			return ""
		}
	}

	// 填满连接缓冲区
	payload := make([]byte, 64<<10)
	fillQueue := func(id string) {
		t.Helper()
		for range 4096 {
			err := hub.SendTo(id, payload)
			if errors.Is(err, wsx.ErrSendQueueFull) {
				return
			}
			if err != nil {
				t.Fatalf("SendTo: %v", err)
			}
		}
		t.Fatal("慢客户端的发送队列没有填满")
	}

	waitUntil := func(condition func() bool) {
		t.Helper()

		deadline := time.Now().Add(3 * time.Second)

		for !condition() {
			if time.Now().After(deadline) {
				t.Fatal("wait condition timeout")
			}

			time.Sleep(10 * time.Millisecond)
		}
	}

	t.Run("send_to_returns_queue_full", func(t *testing.T) {
		slow := dial(t)
		slowID := track(slow)
		fillQueue(slowID)
		if _, ok := hub.Get(slowID); !ok {
			t.Fatal("单发遇到满队列时，慢客户端应仍在 Hub 中")
		}
	})

	t.Run("group_broadcast_reaches_healthy_client", func(t *testing.T) {
		waitUntil(func() bool {
			return hub.Count() == 0
		})
		slow, fast := dial(t), dial(t)
		const group = "room1"
		send(slow, "join:"+group)
		send(fast, "join:"+group)
		receive(slow, "joined:"+group)
		receive(fast, "joined:"+group)

		slowID := track(slow)
		fastID := track(fast)

		// 此时两个客户端都在组内
		if got := hub.GroupCount(group); got != 2 {
			t.Fatalf("expected 2 members, got %d", got)
		}

		// 慢客户端停止读取，制造背压
		fillQueue(slowID)

		// 向整个组广播
		hub.BroadcastToGroup(group, []byte("hello"))

		// 正常客户端必须收到广播
		receive(fast, "hello")

		// 正常客户端仍然存在
		if _, ok := hub.Get(fastID); !ok {
			t.Fatal("fast client was unexpectedly removed")
		}

		// 再次发送，验证正常客户端仍可接收
		if err := hub.SendTo(fastID, []byte("check")); err != nil {
			t.Fatal(err)
		}

		receive(fast, "check")
	})

	t.Run("broadcast_reaches_healthy_clients", func(t *testing.T) {
		waitUntil(func() bool {
			return hub.Count() == 0
		})
		const clientsCount = 10
		slow := dial(t)
		slowID := track(slow)

		fastClients := make(
			[]*websocket.Conn, 0, clientsCount-1,
		)
		// 注册正常客户端
		for i := 0; i < clientsCount-1; i++ {
			conn := dial(t)

			// 确保服务端已经完成注册
			_ = track(conn)

			fastClients = append(fastClients, conn)
		}

		// 检查连接个数
		if got := hub.Count(); got != clientsCount {
			t.Fatalf(
				"expected %d clients, got %d",
				clientsCount, got,
			)
		}

		// 只对慢客户端施加压力
		fillQueue(slowID)

		// 全局广播
		hub.Broadcast([]byte("hello"))

		// 所有正常客户端都必须收到
		for _, conn := range fastClients {
			receive(conn, "hello")
		}

	})

}

// 并发测试
func TestWebSocketConcurrency(t *testing.T) {
	const clientsCount = 10

	cfg := core.DefaultConfig()
	cfg.DisableDefaultMiddleware = true
	app := fuse.Default(cfg)
	hub := wsx.NewHub()

	server := httptest.NewServer(app.HTTP())
	defer server.Close()
	url := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws"

	app.HTTP().GET("/ws", wsx.Upgrade(func(c *wsx.WsContext) error {
		return c.Send(c.Data)
	}, wsx.WithHub(hub)))

	dial := func(t *testing.T) *websocket.Conn {
		t.Helper()
		conn, _, err := websocket.DefaultDialer.Dial(url, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = conn.Close()
		})
		return conn
	}

	send := func(conn *websocket.Conn, msg string) {
		t.Helper()
		_ = conn.SetWriteDeadline(time.Now().Add(3 * time.Second))
		if err := conn.WriteMessage(websocket.TextMessage, []byte(msg)); err != nil {
			t.Fatal(err)
		}

	}
	receive := func(conn *websocket.Conn, expected string) {
		t.Helper()
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		_, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != expected {
			t.Fatalf("expected %q, got %q", expected, string(data))
		}
	}

	waitUntil := func(condition func() bool) {
		t.Helper()

		deadline := time.Now().Add(3 * time.Second)

		for !condition() {
			if time.Now().After(deadline) {
				t.Fatal("wait condition timeout")
			}

			time.Sleep(10 * time.Millisecond)
		}
	}

	t.Run("concurrent_echo", func(t *testing.T) {
		wg := sync.WaitGroup{}
		for i := range clientsCount {
			wg.Add(1)
			wg.Go(func() {
				conn := dial(t)
				for j := range 1000 {
					message := "client-" + strconv.Itoa(i) + "/msg-" + strconv.Itoa(j)
					send(conn, message)
					receive(conn, message)
				}
				wg.Done()
			})
		}
		wg.Wait()
	})

	t.Run("broadcast_reaches_all_clients", func(t *testing.T) {
		const expectedMessageCount = 50
		const message = "hello"
		wg := sync.WaitGroup{}
		for i := range clientsCount {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				conn := dial(t)
				for n := 0; n < expectedMessageCount; n++ {
					receive(conn, message)
				}
			}(i)

		}
		// 等到客户端连接完毕再开始广播
		waitUntil(func() bool { return hub.Count() == clientsCount })

		for range expectedMessageCount {
			hub.Broadcast([]byte(message))
		}
		wg.Wait()
	})

	t.Run("disconnect_during_broadcast", func(t *testing.T) {
		const messages = 64

		// 等上一组的连接注销，再建立这一组的连接。
		waitUntil(func() bool { return hub.Count() == 0 })
		leaving := dial(t)
		staying := dial(t)
		waitUntil(func() bool { return hub.Count() == 2 })

		started := make(chan struct{})
		done := make(chan struct{})
		go func() {
			defer close(done)
			close(started)
			for i := range messages {
				hub.Broadcast([]byte("msg-" + strconv.Itoa(i)))
			}
		}()
		<-started
		if err := leaving.Close(); err != nil {
			t.Fatal(err)
		}

		for i := range messages {
			receive(staying, "msg-"+strconv.Itoa(i))
		}
		<-done

		waitUntil(func() bool { return hub.Count() == 1 })
		hub.Broadcast([]byte("still alive"))
		receive(staying, "still alive")
	})
}

const wsBenchTimeout = 5 * time.Second

func wsBenchURL(b *testing.B, handler core.HandlerFunc) string {
	b.Helper()
	cfg := core.DefaultConfig()
	cfg.DisableDefaultMiddleware = true
	app := fuse.Default(cfg)
	app.HTTP().GET("/ws", handler)
	server := httptest.NewServer(app.HTTP())
	b.Cleanup(server.Close)
	url := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws"
	return url
}

func webSocketEcho(c *wsx.WsContext) error {
	return c.Send(c.Data)
}

func wsBenchBroadcast(b *testing.B, total, groupSize int) {
	b.Helper()

	hub := wsx.NewHub()
	// 分组广播还是全员广播
	url := wsBenchURL(b, wsx.Upgrade(func(c *wsx.WsContext) error {
		if groupSize > 0 {
			if err := c.Join(string(c.Data)); err != nil {
				return err
			}
		}
		return c.Send(c.Data)
	}, wsx.WithHub(hub)))

	broadcast := hub.Broadcast
	recipientCount := total
	if groupSize > 0 {
		broadcast = func(p []byte) { hub.BroadcastToGroup("0", p) }
		recipientCount = groupSize
	}

	dialer := websocket.Dialer{HandshakeTimeout: wsBenchTimeout}
	recipients := make([]*websocket.Conn, 0, recipientCount)
	for i := range total {
		conn, _, err := dialer.Dial(url, nil)
		if err != nil {
			b.Fatal(err)
		}
		b.Cleanup(func() { _ = conn.Close() })
		ready := "ready"
		if groupSize > 0 {
			ready = strconv.Itoa(i / groupSize)
		}
		// 检测是否注册成功
		if err := conn.SetWriteDeadline(time.Now().Add(wsBenchTimeout)); err != nil {
			b.Fatal(err)
		}
		if err := conn.WriteMessage(websocket.TextMessage, []byte(ready)); err != nil {
			b.Fatalf("register client %d: %v", i, err)
		}
		_ = conn.SetReadDeadline(time.Now().Add(wsBenchTimeout))
		if _, got, err := conn.ReadMessage(); err != nil || !bytes.Equal(got, []byte(ready)) {
			b.Fatalf("register client %d: %v", i, err)
		}
		// 只保留第一个组的连接
		if i < recipientCount {
			recipients = append(recipients, conn)
		}
	}
	if got := hub.Count(); got != total {
		b.Fatalf("expected %d clients, got %d", total, got)
	}
	if groupSize > 0 {
		if got := hub.GroupCount("0"); got != groupSize {
			b.Fatalf("group count = %d, want %d", got, groupSize)
		}
	}
	// 记录收到信息的连接数
	payload := make([]byte, 64)
	delivered := 0
	b.ReportAllocs()
	for b.Loop() {
		broadcast(payload)
		for i, conn := range recipients {

			_ = conn.SetReadDeadline(time.Now().Add(wsBenchTimeout))
			if _, got, err := conn.ReadMessage(); err != nil || !bytes.Equal(got, payload) {
				b.Fatalf("register client %d: %v", i, err)
			}
			delivered++
		}
	}
	if got := hub.Count(); got != total {
		b.Fatalf("Hub count after broadcasts = %d, want %d", got, total)
	}
	seconds := b.Elapsed().Seconds()
	b.ReportMetric(float64(b.N)/seconds, "broadcasts/s")
	b.ReportMetric(float64(delivered)/seconds, "deliveries/s")
}

// 单连接发送信息并回复
func BenchmarkWebsocketEcho(b *testing.B) {
	for _, size := range []int{64, 1 << 10, 4 << 10, 64 << 10} {
		b.Run(fmt.Sprintf("bytes=%d", size), func(b *testing.B) {
			payload := make([]byte, size)
			url := wsBenchURL(b, wsx.Upgrade(webSocketEcho))

			dialer := websocket.Dialer{HandshakeTimeout: wsBenchTimeout}
			conn, _, err := dialer.Dial(url, nil)
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() { _ = conn.Close() })
			// 预热一次
			_ = conn.SetWriteDeadline(time.Now().Add(wsBenchTimeout))
			if err := conn.WriteMessage(websocket.TextMessage, payload); err != nil {
				b.Fatal(err)
			}
			_ = conn.SetReadDeadline(time.Now().Add(wsBenchTimeout))
			if _, got, err := conn.ReadMessage(); err != nil || !bytes.Equal(got, payload) {
				b.Fatalf("warmup: err=%v", err)
			}
			b.ReportAllocs()
			for b.Loop() {
				_ = conn.SetWriteDeadline(time.Now().Add(wsBenchTimeout))
				if err := conn.WriteMessage(websocket.TextMessage, payload); err != nil {
					b.Fatal(err)
				}
				_ = conn.SetReadDeadline(time.Now().Add(wsBenchTimeout))
				kind, got, err := conn.ReadMessage()
				if err != nil {
					b.Fatal(err)
				}
				if kind != websocket.TextMessage || !bytes.Equal(got, payload) {
					b.Fatalf("warmup: kind=%d got=%x", kind, got)
				}
			}
			b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "roundtrips/s")
		})
	}
}

// 多连接发送信息并回复
func BenchmarkWebsocketConcurrentEcho(b *testing.B) {
	for _, count := range []int{1, 10, 100, 1000} {
		b.Run(fmt.Sprintf("clients=%d", count), func(b *testing.B) {
			payload := make([]byte, 1<<10)
			url := wsBenchURL(b, wsx.Upgrade(webSocketEcho))
			dialer := websocket.Dialer{HandshakeTimeout: wsBenchTimeout}
			conns := make([]*websocket.Conn, count)
			for i := range conns {
				conn, _, err := dialer.Dial(url, nil)
				if err != nil {
					b.Fatal(err)
				}
				b.Cleanup(func() { _ = conn.Close() })
				conns[i] = conn
				// 预热
				_ = conn.SetWriteDeadline(time.Now().Add(wsBenchTimeout))
				if err := conn.WriteMessage(websocket.TextMessage, payload); err != nil {
					b.Fatal(err)
				}
				_ = conn.SetReadDeadline(time.Now().Add(wsBenchTimeout))
				if _, _, err := conn.ReadMessage(); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportAllocs()

			var wg sync.WaitGroup
			var recordError sync.Once
			var firstError error
			// 控制多个worker并发跑
			start := make(chan struct{})
			for i, conn := range conns {
				// 每个worker要跑的次数
				ops := b.N / count
				if i < b.N%count {
					ops++
				}
				wg.Go(func() {
					<-start
					for range ops {
						_ = conn.SetWriteDeadline(time.Now().Add(wsBenchTimeout))
						if err := conn.WriteMessage(websocket.TextMessage, payload); err != nil {
							recordError.Do(func() {
								firstError = fmt.Errorf("client %d: %w", i, err)
							})
						}
						_ = conn.SetReadDeadline(time.Now().Add(wsBenchTimeout))
						_, _, err := conn.ReadMessage()
						if err != nil {
							recordError.Do(func() {
								firstError = fmt.Errorf("client %d: %w", i, err)
							})
						}

					}
				})
			}
			b.ReportAllocs()
			b.ResetTimer()
			close(start)
			wg.Wait()
			b.StopTimer()
			if firstError != nil {
				b.Fatal(firstError)
			}
			b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "roundtrips/s")
		})
	}
}

// 测试 Hub 向全部连接广播消息的性能
func BenchmarkWebsocketBroadcast(b *testing.B) {
	for _, count := range []int{10, 100, 1000} {
		b.Run(fmt.Sprintf("clients=%d", count), func(b *testing.B) {
			wsBenchBroadcast(b, count, 0)
		})
	}
}

// 测试分组广播的性能，以及不同分组规模下的开销
func BenchmarkWebsocketBroadcastToGroup(b *testing.B) {
	for _, tc := range []struct {
		total, groupSize int
	}{
		{100, 10},
		{1000, 10},
		{1000, 100},
		{1000, 1000},
	} {
		b.Run(fmt.Sprintf("clients=%d/members=%d", tc.total, tc.groupSize), func(b *testing.B) {
			wsBenchBroadcast(b, tc.total, tc.groupSize)
		})
	}
}

// 测试 Client.Send 的入队、锁竞争和内存复制开销
func BenchmarkClientSend(b *testing.B) {
	payload := make([]byte, 64)
	cfg := wsx.DefaultConfig()

	b.Run("enqueue_and_drain", func(b *testing.B) {
		client := wsx.NewClient(nil, nil, cfg)
		queued := 0

		b.ReportAllocs()
		for b.Loop() {
			if queued == 256 {
				b.StopTimer()
				client = wsx.NewClient(nil, nil, cfg)
				queued = 0
				b.StartTimer()
			}

			if err := client.Send(payload); err != nil {
				b.Fatal(err)
			}
			queued++
		}
	})

	b.Run("queue_full", func(b *testing.B) {
		client := wsx.NewClient(nil, nil, cfg)

		// 计时前填满队列。
		for {
			err := client.Send(payload)
			if errors.Is(err, wsx.ErrSendQueueFull) {
				break
			}
			if err != nil {
				b.Fatal(err)
			}
		}
		b.ReportAllocs()
		for b.Loop() {
			if err := client.Send(payload); !errors.Is(err, wsx.ErrSendQueueFull) {
				b.Fatalf("Send() = %v，期望 ErrSendQueueFull", err)
			}
		}
	})
}

// 测试 WebSocket 握手、Client 创建、注册和断连清理的开销
func BenchmarkWebsocketConnect(b *testing.B) {
	hub := wsx.NewHub()
	// 退出通道
	exited := make(chan struct{})
	upgrade := wsx.Upgrade(func(ctx *wsx.WsContext) error {
		return nil
	}, wsx.WithHub(hub))
	url := wsBenchURL(b, func(c core.Ctx) core.Result {
		defer func() { exited <- struct{}{} }()
		return upgrade(c)
	})
	dialer := websocket.Dialer{HandshakeTimeout: wsBenchTimeout}
	timer := time.NewTimer(wsBenchTimeout)
	timer.Stop()
	defer timer.Stop()

	for b.Loop() {
		// 证明客户端握手成功
		conn, _, err := dialer.Dial(url, nil)
		if err != nil {
			b.Fatal(err)
		}
		// 成功后立刻关闭连接
		if err := conn.Close(); err != nil {
			b.Fatal(err)
		}

		// 证明服务端成功升级
		timer.Reset(wsBenchTimeout)
		select {
		case <-exited:
			timer.Stop()
		case <-timer.C:
			b.Fatal("WebSocket handler did not finish")
		}
		if got := hub.Count(); got != 0 {
			b.Fatalf("Hub still has %d clients after disconnect", got)
		}
	}

	b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "connections/s")
}
