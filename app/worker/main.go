// Command worker 是时钟进程：注册 xxl-job 执行器，wb-ticker 的每次触发执行到期的 SQL 数据源、
// 唤醒推迟到期的任务、重试失败的 Lark 通知。人工操作经 gRPC 接口进入，不经过这里。
//
//	go run ./app/worker -f app/worker/etc/worker.yaml
package main

import (
	"context"
	"flag"
	"os/signal"
	"syscall"
	"time"

	"github.com/zeromicro/go-zero/core/conf"
	"github.com/zeromicro/go-zero/core/logx"

	"github.com/alex2025-sh/ai-workbench/internal/bootstrap"
	"github.com/alex2025-sh/ai-workbench/internal/ticker"
)

// Config 是 worker 的配置文件结构。
type Config struct {
	bootstrap.Config
	Log    logx.LogConf `json:",optional"`
	Ticker struct {
		Mode     string              `json:",default=local,options=local|xxljob"`
		Interval time.Duration       `json:",default=30s"` // local 模式的触发间隔
		XxlJob   ticker.XxlJobConfig `json:",optional"`
	} `json:",optional"`
}

var configFile = flag.String("f", "app/worker/etc/worker.yaml", "config file")

func main() {
	flag.Parse()
	var c Config
	conf.MustLoad(*configFile, &c)
	logx.MustSetup(c.Log)

	svc, err := bootstrap.Build(c.Config, nil)
	if err != nil {
		logx.Must(err)
	}
	svc.LogPluginIssues(context.Background()) // 只告警，不阻止启动
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	switch c.Ticker.Mode {
	case "xxljob":
		logx.Infof("worker: ticker via xxl-job %s (app %s)", c.Ticker.XxlJob.AdminAddr, c.Ticker.XxlJob.AppName)
		logx.Must(ticker.RunXxlJob(ctx, svc.Ticker, c.Ticker.XxlJob))
	default:
		logx.Infof("worker: local ticker every %s", c.Ticker.Interval)
		ticker.RunLocal(ctx, svc.Ticker, c.Ticker.Interval)
	}
	svc.Plugins.Wait()
	svc.Notify.Wait() // 等待进行中的通知投递
}
