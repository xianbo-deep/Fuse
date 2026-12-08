package ssex

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/xianbo-deep/Fuse/httpx"
)

var (
	ErrStreamClosed = errors.New("sse stream closed")
)

// Stream 是 SSE 模块暴露给用户的流式上下文
type Stream struct {
	ctx    *httpx.Ctx
	reqCtx context.Context
	mu     sync.Mutex
	cancel context.CancelFunc
	cfg    Config
}

// NewStream 返回 [Stream] 实例。
func NewStream(ctx *httpx.Ctx, cfg Config) *Stream {
	reqCtx, cancel := context.WithCancel(
		ctx.Request.Context(),
	)
	return &Stream{
		ctx:    ctx,
		reqCtx: reqCtx,
		cancel: cancel,
		cfg:    cfg,
	}
}

func (s *Stream) Done() <-chan struct{} {
	return s.reqCtx.Done()
}

func (s *Stream) Context() context.Context {
	return s.reqCtx
}

func (s *Stream) Close() {
	s.cancel()

	// 等待正在进行的写入结束
	// 让正在执行的写操作结束后再返回 防止调用者回收正在写的writer
	s.mu.Lock()
	s.mu.Unlock()
}

// LastEventID 获取客户端的上一个 eventID
func (s *Stream) LastEventID() string {
	return s.ctx.Request.Header.Get("Last-Event-ID")
}

// write 抽象出来的写数据的方法
func (s *Stream) write(data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	// 获取锁之后要检查是否被关闭
	select {
	case <-s.reqCtx.Done():
		return ErrStreamClosed
	default:
	}

	// 设置写超时需要用到这个
	rc := http.NewResponseController(s.ctx.Writer)

	if s.cfg.WriteTimeout > 0 {
		err := rc.SetWriteDeadline(
			time.Now().Add(s.cfg.WriteTimeout),
		)
		if err != nil {
			s.cancel()
			return err
		}
	}
	if _, err := s.ctx.Writer.Write(data); err != nil {
		s.cancel()
		return err
	}

	if err := rc.Flush(); err != nil {
		s.cancel()
		return err
	}
	if s.cfg.WriteTimeout > 0 {
		// 当前事件发送完成，清除写入期限
		if err := rc.SetWriteDeadline(time.Time{}); err != nil {
			s.cancel()
			return err
		}
	}

	return nil
}

// Send 便捷发送接口
func (s *Stream) Send(event string, data any) error {
	return s.SendEvent(Event{
		Name: event,
		Data: data,
	})
}

// SendEvent 发送完整 SSE 事件
func (s *Stream) SendEvent(event Event) error {
	payload, err := encodeEvent(event)
	if err != nil {
		return err
	}

	return s.write(payload)
}

// startHeartBeat 执行心跳检测，会单独开启一个协程执行此任务，因此要防止资源泄漏。
//
// 发送 ping 时添加写锁，防止流式传输信息与心跳检测任务冲突，保证线程安全。
//
// 使用定时器每隔10s执行一次 ping ，防止 TCP 连接无字节传输时网关（如Nginx）对连接进行掐断。
//
// 对用户请求的 Context 的 Done 通道进行监听，在用户断连时可以停止心跳检测，防止资源泄漏。
func (s *Stream) startHeartBeat() {
	if s.cfg.PingInterval <= 0 {
		return
	}
	ticker := time.NewTicker(s.cfg.PingInterval)
	defer ticker.Stop()

	for {
		select {
		case <-s.Done():
			return
		case <-ticker.C:
			if err := s.write([]byte(":ping\n\n")); err != nil {
				return
			}
		}
	}
}
