package wsx

import (
	"errors"
	"sync"
	"sync/atomic"
)

var (
	ErrHubNotEnabled  = errors.New("websocket hub not enabled")
	ErrClientNotFound = errors.New("websocket client not found")
)

// Hub 由使用人员按需注册 用于管理 websocket 连接的客户端
type Hub struct {
	clients map[string]*Client
	groups  map[string]map[string]*Client
	mu      sync.RWMutex
	nextID  atomic.Uint64
}

func NewHub() *Hub {
	return &Hub{
		clients: make(map[string]*Client),
		groups:  make(map[string]map[string]*Client),
	}
}

// register 往 Hub 注册连接
func (h *Hub) register(c *Client) {
	h.mu.Lock()
	h.clients[c.id] = c
	h.mu.Unlock()
}

// unregister 注销连接 并清理他的所有分组关系
func (h *Hub) unregister(c *Client) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.clients[c.id] == c {
		delete(h.clients, c.id)
	}
	for group, members := range h.groups {
		delete(members, c.ID())

		if len(members) == 0 {
			delete(h.groups, group)
		}
	}
}

// Broadcast 向所有客户端广播信息
func (h *Hub) Broadcast(msg []byte) {
	h.mu.RLock()

	clients := make([]*Client, 0, len(h.clients))
	for _, c := range h.clients {
		clients = append(clients, c)
	}
	h.mu.RUnlock()
	for _, client := range clients {
		if err := client.Send(msg); err != nil {
			client.Close()
		}
	}
}

// Count 返回客户端数量
func (h *Hub) Count() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.clients)
}

// GroupCount 查询指定分组的成员数量
func (h *Hub) GroupCount(group string) int {
	h.mu.RLock()
	defer h.mu.RUnlock()

	return len(h.groups[group])
}

// SendTo 向特定客户端发送消息
func (h *Hub) SendTo(id string, msg []byte) error {
	c, ok := h.Get(id)
	if !ok {
		return ErrClientNotFound
	}

	return c.Send(msg)
}

// Get 获取特定客户端
func (h *Hub) Get(id string) (*Client, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	c, ok := h.clients[id]
	return c, ok
}

// join 客户端加入组
func (h *Hub) join(group string, c *Client) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.clients[c.ID()] != c {
		return ErrClientNotFound
	}
	if h.groups[group] == nil {
		h.groups[group] = make(map[string]*Client)
	}
	h.groups[group][c.ID()] = c
	return nil
}

// leave 客户端离组
func (h *Hub) leave(group string, c *Client) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.clients[c.ID()] != c {
		return ErrClientNotFound
	}
	members, ok := h.groups[group]
	if !ok {
		return nil
	}
	delete(members, c.ID())

	if len(members) == 0 {
		delete(h.groups, group)
	}

	return nil
}

// BroadcastToGroup 向特定组广播信息
func (h *Hub) BroadcastToGroup(
	group string,
	data []byte,
) {
	h.mu.RLock()

	members := h.groups[group]
	clients := make([]*Client, 0, len(members))

	for _, c := range members {
		clients = append(clients, c)
	}

	h.mu.RUnlock()

	for _, c := range clients {
		if err := c.Send(data); err != nil {
			c.Close()
		}
	}
}
