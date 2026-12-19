// Command mockvipops 在本地模拟业务方 VipOps，触发异常的方法见 plugins/gift/mock。不部署。
//
//	go run ./cmd/mockvipops
package main

import (
	"context"
	"flag"
	"log"
	"net"
	"time"

	"google.golang.org/grpc"

	"github.com/alex2025-sh/ai-workbench/plugins/gift/mock"
	"github.com/alex2025-sh/ai-workbench/plugins/gift/pb"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:9190", "gRPC listen address")
	settle := flag.Duration("settle", 2*time.Second, "time from the distribution date to the result")
	flag.Parse()
	l, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatal(err)
	}
	srv := mock.New(time.Now, *settle)
	g := grpc.NewServer(grpc.UnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		resp, err := next(ctx, req)
		calls, jobs := srv.Stats()
		log.Printf("%s err=%v resp={%v} create_calls=%d jobs=%d", info.FullMethod, err, resp, calls, jobs)
		return resp, err
	}))
	pb.RegisterVipOpsServiceServer(g, srv)
	log.Printf("mockvipops: %s", *listen)
	log.Fatal(g.Serve(l))
}
