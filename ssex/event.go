package ssex

import (
	"bytes"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
)

type Event struct {
	ID    string
	Name  string
	Data  any
	Retry time.Duration
}

var (
	ErrInvalidEventName = errors.New("invalid SSE event name")
	ErrInvalidEventID   = errors.New("invalid SSE event id")
	ErrInvalidRetry     = errors.New("invalid SSE retry")
)

func encodeEvent(event Event) ([]byte, error) {
	if strings.ContainsAny(event.Name, "\r\n") {
		return nil, ErrInvalidEventName
	}
	// 校验事件 ID
	if strings.ContainsAny(event.ID, "\r\n\x00") {
		return nil, ErrInvalidEventID
	}

	if event.Retry < 0 {
		return nil, ErrInvalidRetry
	}
	var dataStr string
	switch v := event.Data.(type) {
	case string:
		dataStr = v
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		dataStr = string(b)
	}
	// 统一换行格式
	dataStr = strings.ReplaceAll(dataStr, "\r\n", "\n")
	dataStr = strings.ReplaceAll(dataStr, "\r", "\n")

	var buf bytes.Buffer

	// 写入 Event ID
	if event.ID != "" {
		buf.WriteString("id: ")
		buf.WriteString(event.ID)
		buf.WriteByte('\n')
	}

	// 写入 Event Name
	if event.Name != "" {
		buf.WriteString("event: ")
		buf.WriteString(event.Name)
		buf.WriteByte('\n')
	}

	// 写入 Retry，转换成毫秒
	if event.Retry > 0 {
		buf.WriteString("retry: ")
		// 单位是毫秒
		buf.WriteString(
			strconv.FormatInt(event.Retry.Milliseconds(), 10),
		)
		buf.WriteByte('\n')
	}

	// 写入 Data
	for _, line := range strings.Split(dataStr, "\n") {
		buf.WriteString("data: ")
		buf.WriteString(line)
		buf.WriteByte('\n')
	}

	// 事件结束标记
	buf.WriteByte('\n')
	return buf.Bytes(), nil
}
