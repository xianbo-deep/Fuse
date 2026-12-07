package wsx

import (
	"encoding/json"

	"github.com/xianbo-deep/Fuse/core"
)

// WsContext 是 Websocket 协议中所需的上下文。
//
// 继承了 [core.Ctx] 的方法与成员变量。
//
// 异步任务中不使用 WsContext 管理连接，而是使用 Client 进行管理。
type WsContext struct {
	core.Ctx
	Client  *Client
	MsgType int
	Data    []byte
}

// NewWsContext 返回 [WsContext] 实例。
func NewWsContext(c core.Ctx, client *Client, msgType int, data []byte) *WsContext {
	return &WsContext{
		Ctx:     c,
		Client:  client,
		MsgType: msgType,
		Data:    data,
	}
}

// Send 发送信息到客户端。
//
// 先将信息发送到 WriteChan 只写通道，后续由写泵 [Pump] 真正将信息从服务端发送到客户端。
func (wsc *WsContext) Send(data []byte) error {
	return wsc.Client.Send(data)
}

// BindJSON 将收到的信息绑定在结构体上。
func (wsc *WsContext) BindJSON(obj any) error {

	return json.Unmarshal(wsc.Data, obj)
}

// SendJSON 发送JSON信息。
func (wsc *WsContext) SendJSON(obj any) error {
	data, err := json.Marshal(obj)
	if err != nil {
		return err
	}

	return wsc.Client.Send(data)
}

// Close 用于关闭底层的 TCP 连接。
func (wsc *WsContext) Close() {
	wsc.Client.Close()
}

// Join 当前连接加入分组
func (wsc *WsContext) Join(group string) error {
	return wsc.Client.JoinGroup(group)
}

// Leave 当前连接离开分组
func (wsc *WsContext) Leave(group string) error {
	return wsc.Client.LeaveGroup(group)
}
