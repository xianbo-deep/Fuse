package ssex

import (
	"errors"
	"log"
	"sync"
	"time"

	"github.com/xianbo-deep/Fuse/core"
	"github.com/xianbo-deep/Fuse/httpx"
)

// Option 模式，用于给用户链式调用进行自定义配置。
type Option func(*Config)

// WithPingInterval 设置 Ping 间隔时间。
func WithPingInterval(d time.Duration) Option {
	return func(c *Config) {
		c.PingInterval = d
	}
}

// WithWriteTimeout 设置写超时。
func WithWriteTimeout(d time.Duration) Option {
	return func(c *Config) {
		c.WriteTimeout = d
	}
}

type Config struct {
	PingInterval time.Duration // Ping 的时间间隔
	WriteTimeout time.Duration //写超时
}

func DefaultConfig() Config {
	return Config{
		PingInterval: 10 * time.Second,
		WriteTimeout: 10 * time.Second,
	}
}

// SSEHandlerFunc 是 func(c core.Ctx, stream *Stream) error 的类型别名，用户需要返回这个类型方法用于 Http 到 SSE 的升级。
type SSEHandlerFunc func(c core.Ctx, stream *Stream) error

// Upgrade 协议升级器，用户将用户传入的 [SSEHandlerFunc] 转换成 HTTP 模块需要的 [core.HandlerFunc]。
func Upgrade(sseHandler SSEHandlerFunc, opts ...Option) core.HandlerFunc {
	cfg := DefaultConfig()
	for _, opt := range opts {
		opt(&cfg)
	}
	return func(c core.Ctx) core.Result {
		// 类型断言
		ctx, ok := c.(*httpx.Ctx)
		if !ok {
			return c.Fail(core.CodeBadRequest, "can not upgrade to sse without http request")
		}

		// 初始化stream实例
		stream := NewStream(ctx, cfg)

		// 管理心跳协程生命周期
		var wg sync.WaitGroup

		defer func() {
			stream.Close()
			wg.Wait()
		}()

		// 设置SSE响应头
		ctx.SetSSEHeader()

		// 初始响应也使用统一的写入逻辑
		if err := stream.write(nil); err != nil {
			return core.Result{}
		}

		// 启动心跳
		if cfg.PingInterval > 0 {
			wg.Add(1)

			go func() {
				defer wg.Done()
				stream.startHeartBeat()
			}()
		}

		// 执行业务逻辑
		if err := sseHandler(ctx, stream); err != nil {
			if !errors.Is(err, ErrStreamClosed) && !errors.Is(err, ErrInvalidEventName) {
				log.Printf("sse handler err: %v", err)
			}
		}

		return core.Result{}
	}
}
