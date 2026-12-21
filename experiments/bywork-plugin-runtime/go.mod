module bywork.internal/pluginruntime

go 1.27.5

require (
	bywork.internal/plugins/request-gift v0.0.0
	github.com/alex2025-sh/ai-workbench v0.0.0-20261019134307-5e663b92221a
	github.com/expr-lang/expr v1.18.2
	github.com/santhosh-tekuri/jsonschema/v6 v6.0.2
)

require golang.org/x/text v0.34.0 // indirect

replace bywork.internal/plugins/request-gift => ./third_party/request-gift
