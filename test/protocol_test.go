package test

import (
	"bytes"
	"io"
	"net"
	"testing"
	"time"

	"github.com/xianbo-deep/Fuse/mux"
)

type protocolBenchConn struct {
	net.Conn
	closed bool
	input  bytes.Reader
}

func (c *protocolBenchConn) Read(p []byte) (int, error) {
	return c.input.Read(p)
}

func (*protocolBenchConn) SetReadDeadline(time.Time) error {
	return nil
}

func (c *protocolBenchConn) Close() error {
	c.closed = true
	return nil
}

func (*protocolBenchConn) RemoteAddr() net.Addr {
	return &net.TCPAddr{}
}

func BenchmarkProtocol(b *testing.B) {
	for _, tc := range []struct {
		name  string
		input string
	}{
		{"http1", "GET /ping HTTP/1.1\r\nHost: localhost\r\n\r\n"},
		{"http2", "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			m := mux.NewMultiplexer(&net.TCPAddr{}, time.Second)
			http1 := m.Match(mux.IsHTTP1)
			http2 := m.Match(mux.IsHTTP2)

			dst := http1
			if tc.name == "http2" {
				dst = http2
			}
			conn := &protocolBenchConn{}
			payload := []byte(tc.input)

			b.ReportAllocs()
			for b.Loop() {
				conn.input.Reset(payload)
				m.Serve(conn)

				accepted, err := dst.Accept()
				if err != nil {
					b.Fatal(err)
				}
				_ = accepted.Close()
			}
		})
	}
}

// 测试连接是否能分发给HTTP1驱动
func TestProtocolHTTP1(t *testing.T) {
	input := "GET /ping HTTP/1.1\r\nHost: localhost\r\n\r\n"
	payload := []byte(input)

	m := mux.NewMultiplexer(&net.TCPAddr{}, time.Second)
	http1 := m.Match(mux.IsHTTP1)
	defer http1.Close()

	conn := &protocolBenchConn{}
	conn.input.Reset(payload)

	m.Serve(conn)
	accepted, err := http1.Accept()
	if err != nil {
		t.Fatal(err)
	}
	_ = accepted.Close()
}

// 测试连接是否能分发给HTTP2驱动
func TestProtocolHTTP2(t *testing.T) {
	input := "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"
	payload := []byte(input)

	m := mux.NewMultiplexer(&net.TCPAddr{}, time.Second)
	http2 := m.Match(mux.IsHTTP2)
	defer http2.Close()

	conn := &protocolBenchConn{}
	conn.input.Reset(payload)

	m.Serve(conn)
	accepted, err := http2.Accept()
	if err != nil {
		t.Fatal(err)
	}
	_ = accepted.Close()

}

// 遇到不认识的协议
func TestProtocolUnmatch(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input string
	}{
		{"TLS", "\x16\x03\x01\x00\x00"},
		{"SSH", "SSH-2.0-OpenSSH\r\n"},
		{"Empty", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := mux.NewMultiplexer(&net.TCPAddr{}, time.Second)
			m.Match(mux.IsHTTP1)
			m.Match(mux.IsHTTP2)

			conn := &protocolBenchConn{}
			conn.input.Reset([]byte(tc.input))
			m.Serve(conn)

			if !conn.closed {
				t.Fatal("unmatched connection was not closed")
			}

		})
	}
}

func TestProtocolReplay(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input string
	}{
		{"http1", "GET /ping HTTP/1.1\r\nHost: localhost\r\n\r\n"},
		{"http2", "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := mux.NewMultiplexer(&net.TCPAddr{}, time.Second)
			http1 := m.Match(mux.IsHTTP1)
			http2 := m.Match(mux.IsHTTP2)
			defer http1.Close()
			defer http2.Close()

			conn := &protocolBenchConn{}
			raw := []byte(tc.input)
			conn.input.Reset(raw)
			m.Serve(conn)

			dst := http1
			if tc.name == "http2" {
				dst = http2
			}

			accepted, err := dst.Accept()
			if err != nil {
				t.Fatal(err)
			}
			defer accepted.Close()

			got, err := io.ReadAll(accepted)
			if err != nil {
				t.Fatalf("read all: %v", err)
			}
			if !bytes.Equal(got, raw) {
				t.Fatalf("downstream got %q, want %q", got, tc.input)
			}

		})
	}
}

func TestProtocolFragmentedPreface(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input []string
		want  string
	}{
		{"http1", []string{"GET /ping ", "HTTP/1.1\r\n", "Host: localhost\r\n\r\n"}, "GET /ping HTTP/1.1\r\nHost: localhost\r\n\r\n"},
		{"http2", []string{"PRI * ", "HTTP/2.0\r\n\r\n", "SM\r\n\r\n"}, "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"},
	} {
		m := mux.NewMultiplexer(&net.TCPAddr{}, time.Second)
		http1 := m.Match(mux.IsHTTP1)
		http2 := m.Match(mux.IsHTTP2)
		defer http1.Close()
		defer http2.Close()

		// 返回两个连接 连接之间可互相写 互相读
		server, client := net.Pipe()
		defer server.Close()
		defer client.Close()

		dst := http1
		if tc.name == "http2" {
			dst = http2
		}

		go func() {
			defer client.Close()
			for _, part := range tc.input {
				if _, err := io.WriteString(client, part); err != nil {
					return
				}
			}
		}()

		m.Serve(server)
		accepted := make(chan net.Conn, 1)
		go func() {
			conn, _ := dst.Accept()
			accepted <- conn
		}()

		select {
		case conn := <-accepted:
			defer conn.Close()
			got := make([]byte, len(tc.want))
			if _, err := io.ReadFull(conn, got); err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Fatalf("got %q, want %q", string(got), tc.want)
			}
		case <-time.After(time.Second):
			t.Fatalf("fragmented preface did not reach the %s listener ", tc.name)
		}
	}

}
