package wsx

import (
	"errors"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/xianbo-deep/Fuse/core"
)

var (
	ErrClientClosed  = errors.New("websocket client closed")
	ErrSendQueueFull = errors.New("websocket send queue full")
)

type Message struct {
	Type int
	Data []byte
}

type Client struct {
	id string

	conn *websocket.Conn
	done chan struct{}
	cfg  Config
	hub  *Hub

	send chan Message

	mu     sync.RWMutex
	closed bool

	closeOnce sync.Once
}

func NewClient(
	conn *websocket.Conn,
	hub *Hub,
	cfg Config,
) *Client {
	return &Client{
		id:   uuid.NewString(),
		conn: conn,
		hub:  hub,
		send: make(chan Message, 256),
		done: make(chan struct{}),
		cfg:  cfg,
	}
}

// Send 客户端往服务端发送信息
func (c *Client) Send(data []byte) error {
	return c.sendMessage(websocket.TextMessage, data)
}

// Done 返回监听客户端是否被关闭的通道
func (c *Client) Done() <-chan struct{} {
	return c.done
}

// ID 返回客户端ID
func (c *Client) ID() string {
	return c.id
}

// sendMessage 发送信息给通道
func (c *Client) sendMessage(msgType int, data []byte) error {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.closed {
		return ErrClientClosed
	}

	msg := Message{
		Type: msgType,
		Data: data,
	}

	select {
	case c.send <- msg:
		return nil
	default:
		return ErrSendQueueFull
	}
}

// Close 原子性关闭
func (c *Client) Close() {
	c.closeOnce.Do(func() {
		c.mu.Lock()
		c.closed = true
		close(c.done)
		c.mu.Unlock()

		_ = c.conn.Close()

		if c.hub != nil {
			c.hub.unregister(c)
		}
	})
}

// ReadPump 读泵 服务端读取客户端发送过来的数据
func (c *Client) ReadPump(ctx core.Ctx, handler WsHandlerFunc) {
	defer c.Close()
	if err := c.conn.SetReadDeadline(time.Now().Add(c.cfg.WaitTimeout)); err != nil {
		return
	}
	c.conn.SetPongHandler(func(string) error {
		return c.conn.SetReadDeadline(
			time.Now().Add(c.cfg.WaitTimeout),
		)
	})
	for {
		msgType, data, err := c.conn.ReadMessage()
		if err != nil {
			return
		}
		wsctx := NewWsContext(ctx, c, msgType, data)

		// 执行业务函数
		if err := handler(wsctx); err != nil {
			break
		}
	}
}

// WritePump 写泵 服务端向客户端写数据
func (c *Client) WritePump() {
	defer c.Close()

	ticker := time.NewTicker(c.cfg.PingInterval)
	defer ticker.Stop()

	for {
		select {
		case <-c.done:
			return
		case msg := <-c.send:
			select {
			case <-c.done:
				return
			default:
			}
			err := c.conn.SetWriteDeadline(time.Now().Add(c.cfg.ClientWriteTimeout))
			if err != nil {
				return
			}
			if err := c.conn.WriteMessage(msg.Type, msg.Data); err != nil {
				return
			}
		case <-ticker.C:
			deadline := time.Now().Add(c.cfg.ClientWriteTimeout)
			if err := c.conn.WriteControl(websocket.PingMessage, []byte{}, deadline); err != nil {
				return
			}
		}
	}
}

// JoinGroup 当前连接加入分组
func (c *Client) JoinGroup(group string) error {
	if c.hub == nil {
		return ErrHubNotEnabled
	}
	return c.hub.join(group, c)
}

// LeaveGroup 当前连接离开分组
func (c *Client) LeaveGroup(group string) error {
	if c.hub == nil {
		return ErrHubNotEnabled
	}
	return c.hub.leave(group, c)
}
