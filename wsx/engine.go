package wsx

import (
	"net/http"
	"strings"
	"time"

	"github.com/xianbo-deep/Fuse/core"
	"github.com/xianbo-deep/Fuse/httpx"

	"github.com/gorilla/websocket"
)

// Option 模式，函数式选项模式，用于用户进行链式自定义配置
type Option func(*Config)

// Config Websocket模块的配置。
//
// 待完善。
type Config struct {
	PingInterval       time.Duration // Ping 的时间间隔
	WaitTimeout        time.Duration // 服务端等待的超时时间
	ClientWriteTimeout time.Duration // 客户端写的超时时间
	AllowedOrigins     []string      // 允许跨域的域名列表
	Hub                *Hub          // 全局共享的 Hub
}

// WithPingInterval 设置 Ping 的间隔。
func WithPingInterval(d time.Duration) Option {
	return func(c *Config) {
		c.PingInterval = d
	}
}

// WithWaitTimeout 设置服务端等待超时时间。
func WithWaitTimeout(d time.Duration) Option {
	return func(c *Config) {
		c.WaitTimeout = d
	}
}

// WithClientWriteTimeout 设置客户端写的超时时间。
func WithClientWriteTimeout(d time.Duration) Option {
	return func(c *Config) {
		c.ClientWriteTimeout = d
	}
}

// WithAllowedOrigins 设置允许跨域的域名列表。
func WithAllowedOrigins(origins []string) Option {
	return func(c *Config) {
		c.AllowedOrigins = origins
	}
}

// WithHub 设置全局共享的 Hub
func WithHub(h *Hub) Option {
	return func(c *Config) {
		c.Hub = h
	}
}

// DefaultConfig 默认的 websocket 配置。
func DefaultConfig() Config {
	return Config{
		// PingInterval 每次 ping 间隔时间: 54s
		PingInterval: time.Second * 54,
		// WaitTimeout 等待客户端响应超时时间: 60s
		WaitTimeout: time.Second * 60,
		// ClientWriteTimeout 客户端写超时时间
		ClientWriteTimeout: 10 * time.Second,
		// AllowedOrigins 允许跨域的域名列表
		AllowedOrigins: []string{},
	}
}

// WsHandlerFunc 是 func(ctx *WsContext) error 的类型别名，用户需要传入 [WsHandlerFunc] 以进行 Http 到 Websocket 的协议升级。
type WsHandlerFunc func(ctx *WsContext) error

// Upgrade 协议升级器，将你传入的 [WsHandlerFunc] 转换成 [core.HandlerFunc]，供 Http 模块调用。
func Upgrade(wshandlerFunc WsHandlerFunc, opts ...Option) core.HandlerFunc {
	var cfg = DefaultConfig()
	for _, opt := range opts {
		opt(&cfg)
	}

	// 获取升级器
	upgrader := websocket.Upgrader{
		// 跨域校验
		CheckOrigin: func(r *http.Request) bool {
			if len(cfg.AllowedOrigins) == 0 {
				return true
			}
			// 获取请求头
			origin := r.Header.Get("Origin")
			if origin == "" {
				return false
			}

			// 校验ip
			for _, allowed := range cfg.AllowedOrigins {
				if origin == allowed || strings.Contains(origin, allowed) {
					return true
				}
			}
			return false
		},
	}
	return func(c core.Ctx) core.Result {
		// 类型断言
		ctx, ok := c.(*httpx.Ctx)
		if !ok {
			return c.Fail(core.CodeBadRequest, "can not upgrade to websocket without http request")
		}
		// 获取ResponseWriterWrapper和Request
		w := ctx.Writer
		r := ctx.Request

		// 升级
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return c.Fail(core.CodeInternal, err.Error())
		}

		// 创建 client
		client := NewClient(conn, cfg.Hub, cfg)

		if cfg.Hub != nil {
			cfg.Hub.register(client)
		}

		// 写泵
		go client.WritePump()

		// 读泵
		client.ReadPump(ctx, wshandlerFunc)

		return c.Success(nil)
	}
}
