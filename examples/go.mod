module github.com/codesjoy/yggdrasil/v3/examples

go 1.26.0

require (
	github.com/codesjoy/pkg/basic/xerror v0.0.0-20261214055642-c8e52d45dfa8
	github.com/codesjoy/yggdrasil/v3 v3.0.0
	github.com/codesjoy/yggdrasil/v3/examples/protogen v0.0.0-00010101000000-000000000000
	github.com/robfig/cron/v3 v3.0.1
	go.opentelemetry.io/otel v1.47.0
	go.opentelemetry.io/otel/metric v1.47.0
	go.opentelemetry.io/otel/trace v1.47.0
	google.golang.org/genproto/googleapis/rpc v0.0.0-20260526163538-3dc84a4a5aaa
	google.golang.org/protobuf v1.36.11
)

require (
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/codesjoy/pkg/proto/codesjoy/reason v0.0.0-20260812100337-f4b6f4ac7d17 // indirect
	github.com/codesjoy/pkg/utils v0.0.0-20261214055642-c8e52d45dfa8 // indirect
	github.com/creasty/defaults v1.8.0 // indirect
	github.com/fsnotify/fsnotify v1.9.0 // indirect
	github.com/go-chi/chi/v5 v5.5.1-0.20261018133412-04f7f55a7b5d // indirect
	github.com/go-logr/logr v1.4.4 // indirect
	github.com/go-logr/stdr v1.2.2 // indirect
	github.com/mitchellh/mapstructure v1.5.0 // indirect
	github.com/pelletier/go-toml/v2 v2.4.3 // indirect
	go.opentelemetry.io/auto/sdk v1.2.1 // indirect
	go.opentelemetry.io/contrib/bridges/otelslog v0.21.0 // indirect
	go.opentelemetry.io/otel/log v1.47.0 // indirect
	golang.org/x/net v0.64.0 // indirect
	golang.org/x/sys v0.50.0 // indirect
	golang.org/x/text v0.44.0 // indirect
	google.golang.org/genproto/googleapis/api v0.0.0-20260526163538-3dc84a4a5aaa // indirect
	google.golang.org/grpc v1.83.2 // indirect
	gopkg.in/natefinch/lumberjack.v2 v2.2.1 // indirect
	gopkg.in/yaml.v3 v3.0.1 // indirect
)

replace (
	github.com/codesjoy/yggdrasil/v3 => ../
	github.com/codesjoy/yggdrasil/v3/examples/protogen => ./protogen
)
