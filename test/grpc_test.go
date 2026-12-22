package test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/xianbo-deep/Fuse/core"
	"github.com/xianbo-deep/Fuse/fuse"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	pb "google.golang.org/grpc/interop/grpc_testing"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// 服务端函数对象
type echoServer struct {
	pb.UnimplementedTestServiceServer
	streamExited chan<- struct{}
}

func (*echoServer) UnaryCall(_ context.Context, req *pb.SimpleRequest) (*pb.SimpleResponse, error) {
	if len(req.GetPayload().Body) == 0 {
		return nil, core.NewError(core.CodeBadRequest, "empty payload")
	}
	return &pb.SimpleResponse{Payload: req.Payload}, nil
}

func (s *echoServer) FullDuplexCall(stream pb.TestService_FullDuplexCallServer) error {
	if s.streamExited != nil {
		defer func() {
			s.streamExited <- struct{}{}
		}()
	}
	for {
		req, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := stream.Send(&pb.StreamingOutputCallResponse{Payload: req.GetPayload()}); err != nil {
			return err
		}

	}
}

func TestGPRCUnary(t *testing.T) {
	cfg := core.DefaultConfig()
	cfg.DisableDefaultMiddleware = true
	server := fuse.Default(cfg).GRPC().Server()
	// 注册函数到server
	pb.RegisterTestServiceServer(server, &echoServer{})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(ln) }()
	t.Cleanup(func() {
		server.Stop()
		if err := <-done; err != nil && !errors.Is(err, grpc.ErrServerStopped) {
			t.Errorf("gRPC Serve: %v", err)
		}
	})

	conn, _ := grpc.NewClient("passthrough:///"+ln.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	t.Cleanup(func() {
		_ = conn.Close()
	})
	client := pb.NewTestServiceClient(conn)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for _, tc := range []struct {
		name string
		data string
		code codes.Code
		biz  int
	}{
		{"success", "hello", codes.OK, core.CodeSuccess},
		{"bad_request", "", codes.InvalidArgument, core.CodeBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// 响应尾
			var trailer metadata.MD
			got, err := client.UnaryCall(ctx, &pb.SimpleRequest{
				Payload: &pb.Payload{Body: []byte(tc.data)},
			}, grpc.Trailer(&trailer))
			if status.Code(err) != tc.code {
				t.Fatalf("RPC error = %v, want status %v", err, tc.code)
			}
			if tc.code == codes.OK && string(got.GetPayload().GetBody()) != tc.data {
				t.Fatalf("payload = %q, want %q", got.GetPayload().GetBody(), tc.data)
			}
			if values := trailer.Get("x-biz-code"); !slices.Equal(values, []string{strconv.Itoa(tc.biz)}) {
				t.Fatalf("x-biz-code = %v, want %d", values, tc.biz)
			}
		})
	}
}

// 流式GRPC测试
func TestGPRCStream(t *testing.T) {
	for _, name := range []string{"half_close", "cancel"} {
		t.Run(name, func(t *testing.T) {
			exited := make(chan struct{}, 1)
			cfg := core.DefaultConfig()
			cfg.DisableDefaultMiddleware = true
			server := fuse.Default(cfg).GRPC().Server()
			pb.RegisterTestServiceServer(server, &echoServer{streamExited: exited})
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- server.Serve(ln) }()
			t.Cleanup(func() {
				server.Stop()
				if err := <-done; err != nil && !errors.Is(err, grpc.ErrServerStopped) {
					t.Errorf("gRPC Serve: %v", err)
				}
			})
			conn, err := grpc.NewClient("passthrough:///"+ln.Addr().String(),
				grpc.WithTransportCredentials(insecure.NewCredentials()))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = conn.Close() })
			client := pb.NewTestServiceClient(conn)

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			stream, err := client.FullDuplexCall(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"one", "two", "three"} {
				if err := stream.Send(&pb.StreamingOutputCallRequest{
					Payload: &pb.Payload{Body: []byte(want)},
				}); err != nil {
					t.Fatal(err)
				}
				got, err := stream.Recv()
				if err != nil {
					t.Fatal(err)
				}
				if string(got.GetPayload().GetBody()) != want {
					t.Fatalf("payload = %q, want %q", got.GetPayload().GetBody(), want)
				}
			}
			// 半关闭 客户端不再发消息 但仍然可以接收消息
			if name == "half_close" {
				if err := stream.CloseSend(); err != nil {
					t.Fatal(err)
				}
				if _, err := stream.Recv(); !errors.Is(err, io.EOF) {
					t.Fatalf("final Recv = %v, want EOF", err)
				}
				if got := stream.Trailer().Get("x-biz-code"); !slices.Equal(got, []string{"0"}) {
					t.Fatalf("x-biz-code = %v, want 0", got)
				}
			} else {
				cancel()
				if _, err := stream.Recv(); status.Code(err) != codes.Canceled {
					t.Fatalf("Recv after cancel = %v, want Canceled", err)
				}
			}
			select {
			case <-exited:
			case <-time.After(5 * time.Second):
				t.Fatal("server stream handler did not exit")
			}
		})
	}
}

// GRPC性能测试
// 原生GRPC和Fuse集成的GRPC
func BenchmarkGPRCUnary(b *testing.B) {
	for _, tc := range []struct {
		name string
		fuse bool
	}{
		{"native", false},
		{"fuse", true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			var server *grpc.Server
			if tc.fuse {
				cfg := core.DefaultConfig()
				cfg.DisableDefaultMiddleware = true
				server = fuse.Default(cfg).GRPC().Server()
			} else {
				server = grpc.NewServer()
			}
			pb.RegisterTestServiceServer(server, &echoServer{})

			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				b.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- server.Serve(ln) }()
			b.Cleanup(func() {
				server.Stop()
				if err := <-done; err != nil && !errors.Is(err, grpc.ErrServerStopped) {
					b.Errorf("gRPC Serve: %v", err)
				}
			})

			conn, err := grpc.NewClient("passthrough:///"+ln.Addr().String(),
				grpc.WithTransportCredentials(insecure.NewCredentials()))
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() { _ = conn.Close() })
			client := pb.NewTestServiceClient(conn)

			ctx, cancel := context.WithTimeout(b.Context(), 30*time.Second)
			defer cancel()
			payload := bytes.Repeat([]byte("x"), 1024)
			req := &pb.SimpleRequest{Payload: &pb.Payload{Body: payload}}
			// 预热
			if _, err := client.UnaryCall(ctx, req); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			for b.Loop() {
				got, err := client.UnaryCall(ctx, req)
				if err != nil {
					b.Fatal(err)
				}
				if !bytes.Equal(got.GetPayload().GetBody(), payload) {
					b.Fatalf("payload = %q, want %q", got.GetPayload().GetBody(), payload)
				}
			}
			b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "rpc/s")
		})
	}
}
