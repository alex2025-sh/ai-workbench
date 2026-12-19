GOCTL ?= goctl
STYLE ?= go_zero

.PHONY: all gen gen-rpc gen-model gen-plugins demo tidy build vet test fmt check validate

all: check

## 代码生成
# 需要 protoc（含 google/protobuf 标准 proto）、protoc-gen-go、protoc-gen-go-grpc 与 goctl：
#   go install github.com/zeromicro/go-zero/tools/goctl@v1.10.2   （与已提交的 internal/model 保持同一版本）
#   go install google.golang.org/protobuf/cmd/protoc-gen-go@latest
#   go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@latest
gen: gen-rpc gen-model tidy

# 对外接口：根据 app/rpc/workbench.proto 生成 zrpc 服务（多 service，需 -m）
gen-rpc:
	cd app/rpc && $(GOCTL) rpc protoc workbench.proto -I . \
		--go_out=. --go-grpc_out=. --zrpc_out=. -m --style $(STYLE)

# 根据 deploy/sql/*.sql 生成 internal/model 下的 *_model.go 与 *_model_gen.go
gen-model:
	$(GOCTL) model mysql ddl --src "deploy/sql/*.sql" --dir internal/model --style $(STYLE)

# 业务方接口的客户端（原样引用对方的 proto），不随 make gen 执行
gen-plugins:
	cd plugins/gift && protoc -I. --go_out=. --go-grpc_out=. vipops.proto

# 启动插件 demo 的后端，说明见 docs/plugin-demo.md
demo:
	./deploy/demo.sh

tidy:
	go mod tidy

## 构建与检查
build:
	go build ./...

vet:
	go vet ./...

test:
	go test ./...

fmt:
	gofmt -s -w .

check: vet test build

# 校验 examples/ 下的任务类型（测试中也会校验）
validate:
	go run ./cmd/wbctl validate examples/task_types/*.yaml
