// Package plugins 登记全部插件。接入新业务：在本目录下加一个子目录（清单 + 可选的连接器），然后在 All 里加一行。
package plugins

import (
	"fmt"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/alex2025-sh/ai-workbench/internal/plugin"
	"github.com/alex2025-sh/ai-workbench/plugins/gift"
	"github.com/alex2025-sh/ai-workbench/plugins/im"
	"github.com/alex2025-sh/ai-workbench/plugins/osop"
)

// Config 是各插件的业务方地址。
type Config struct {
	VipOps string // VipOps gRPC 地址，必填；本地为 cmd/mockvipops
}

// All 返回全部插件。
func All(c Config) ([]plugin.Plugin, error) {
	vipops, err := grpc.NewClient(c.VipOps, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, fmt.Errorf("plugins: vipops: %w", err)
	}
	return []plugin.Plugin{gift.New(vipops), im.New(), osop.New()}, nil
}
