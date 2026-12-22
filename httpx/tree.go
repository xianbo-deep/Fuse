package httpx

import (
	"errors"
	"strings"
)

// 节点类型
const (
	normal uint8 = iota
	param
	wildcard
)

// node 是 radix tree 的节点。
//
// 对于路由参数（如/user/:id），使用一个节点进行单独存储。
type node struct {
	// pattern 完整路由，只在根节点不为空。
	pattern string
	// path 路由当前段
	path string
	// children 当前节点的子节点
	children []*node
	// nodeType 当前节点类型
	nodeType uint8
	// handlers 处理函数
	handlers HandlerChain
}

// insert 根据请求路由往树中插入节点，实行递归插入。
//
// 终止条件为未匹配的路径 path 的长度为 0。
//
// 截取动态路由，若有则实行插入，否则计算未匹配路由和当前节点的公共前缀，根据公共前缀执行静态路由的插入。
//
// 参数说明：
//
//   - path: 当前还未匹配的剩余路径
//   - pattern: 模式串 挂载的路由
//   - isDynamic: 未匹配的剩余路径是否有动态节点
//   - insertPath: 当前层需要进行插入的路径
func (n *node) insert(path string, pattern string, handlers HandlerChain) error {
	if len(path) == 0 {
		n.pattern = pattern
		n.handlers = handlers
		return nil
	}

	// 识别是否是动态节点
	var isDynamic bool
	var insertPath string
	if path[0] == '*' || path[0] == ':' {
		isDynamic = true
		// 截取到下一个'/'出现
		end := strings.IndexByte(path, '/')
		if end == -1 {
			end = len(path)
		}
		insertPath = path[:end]
	} else {
		// 识别到下一个动态文本
		isDynamic = false
		end := -1
		for i := 0; i < len(path); i++ {
			if path[i] == '*' || path[i] == ':' {
				end = i
				break
			}
		}
		// 无动态文本
		if end == -1 {
			end = len(path)
		}
		insertPath = path[:end]
	}

	// 动态部分
	if isDynamic {
		var matchChild *node
		for _, child := range n.children {
			// 是动态节点
			if child.nodeType == wildcard || child.nodeType == param {
				if child.path == insertPath {
					matchChild = child
					break
				}
				// 动态节点路径不符
				return errors.New("route conflict,please check your route")
			}
		}
		if matchChild == nil {
			nodeType := param
			if insertPath[0] == '*' {
				nodeType = wildcard
			}
			matchChild = &node{
				path:     insertPath,
				nodeType: nodeType,
			}
			n.children = append(n.children, matchChild)
		}
		return matchChild.insert(path[len(insertPath):], pattern, handlers)
	}

	if n.nodeType != normal || n.path == "" {
		var matchChild *node
		c := insertPath[0]
		for _, child := range n.children {
			if child.nodeType == normal && child.path[0] == c {
				matchChild = child
			}
		}
		if matchChild != nil {
			return matchChild.insert(path, pattern, handlers)
		} else {
			child := &node{
				path:     insertPath,
				nodeType: normal,
			}
			n.children = append(n.children, child)
			return child.insert(path[len(insertPath):], pattern, handlers)
		}
	}

	// 计算公共前缀的长度
	i := longestCommonPrefix(insertPath, n.path)

	// 公共前缀长度小于当前节点前缀长度
	if i < len(n.path) {
		child := &node{
			path:     n.path[i:],
			children: n.children,
			nodeType: n.nodeType,
			pattern:  n.pattern,
			handlers: n.handlers,
		}

		// 更新公共前缀
		n.path = n.path[:i]
		n.children = []*node{child}
		n.pattern = ""
		n.nodeType = normal
		n.handlers = nil

	}

	// 当前路径还没有插入完毕
	if i < len(insertPath) {
		var matchChild *node
		searchPath := insertPath[i:]

		// 首字母
		c := searchPath[0]

		// 查找当前节点是否和剩余路径有公共前缀
		for _, child := range n.children {
			if child.nodeType == normal && child.path[0] == c {
				matchChild = child
				break
			}
		}

		// 找到了具有公共前缀的子节点
		if matchChild != nil {
			// 递归插入
			return matchChild.insert(path[i:], pattern, handlers)
		} else {
			child := &node{
				path:     searchPath,
				nodeType: normal,
			}
			n.children = append(n.children, child)

			return child.insert(path[len(insertPath):], pattern, handlers)
		}

	} else {
		if len(insertPath) < len(path) {
			return n.insert(path[len(insertPath):], pattern, handlers)
		} else {
			// 路径匹配完毕
			n.pattern = pattern
			n.handlers = handlers
		}
	}
	return nil
}

// longestCommonPrefix 根据传入的字符串返回公共前缀长度。
func longestCommonPrefix(a, b string) int {
	var i int
	length := min(len(a), len(b))
	for i < length && a[i] == b[i] {
		i++
	}
	return i
}

// search 查找匹配的路由节点
//
// path 当前剩余的未匹配路径
func (n *node) search(path string, params map[string]string) *node {
	var searchPath string
	if n.nodeType == normal {
		// 动态类型节点不进行中断
		if len(path) < len(n.path) || !strings.HasPrefix(path, n.path) {
			return nil
		}
		searchPath = path[len(n.path):]
	} else {
		// 获取剩余未匹配的路径
		searchPath = path
	}

	if len(searchPath) == 0 {
		if n.pattern == "" {
			return nil
		}
		return n
	}

	c := searchPath[0]

	// 静态查找
	var matchChild *node
	for _, child := range n.children {
		// 检查 child.path 是否为空
		if child.nodeType == normal && len(child.path) > 0 && child.path[0] == c {
			matchChild = child
			break
		}
	}

	if matchChild != nil {
		res := matchChild.search(searchPath, params)
		if res != nil {
			return res
		}
	}

	// 动态查找

	for _, child := range n.children {
		// 按查询参数进行查找
		if child.nodeType == param {
			end := strings.IndexByte(searchPath, '/')
			if end == -1 {
				end = len(searchPath)
			}
			// 存入参数节点
			params[child.path[1:]] = searchPath[:end]
			// 刚好走完
			if end == len(searchPath) {
				if child.pattern != "" {
					return child
				}
			} else {
				res := child.search(searchPath[end:], params)
				if res != nil {
					return res
				}
			}
			// 回溯 避免浪费内存
			delete(params, child.path[1:])
		}

		// 按通配符进行查找
		if child.nodeType == wildcard {
			params[child.path[1:]] = searchPath
			return child
		}
	}
	return nil
}
