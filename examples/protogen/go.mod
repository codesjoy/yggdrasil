module github.com/codesjoy/yggdrasil/v3/examples/protogen

go 1.26.0

replace github.com/codesjoy/yggdrasil/v3 => ../../

require (
	github.com/codesjoy/pkg/basic/xerror v0.0.0-20261214055642-c8e52d45dfa8
	github.com/codesjoy/pkg/proto/codesjoy/reason v0.0.0-20260812100337-f4b6f4ac7d17
	github.com/codesjoy/yggdrasil/v3 v3.0.0-00010101000000-000000000000
	github.com/go-chi/chi/v5 v5.5.1-0.20261018133412-04f7f55a7b5d
	google.golang.org/genproto/googleapis/api v0.0.0-20260122232226-8e98ce8d340d
	google.golang.org/genproto/googleapis/rpc v0.0.0-20260526163538-3dc84a4a5aaa
	google.golang.org/protobuf v1.36.11
)

require (
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/codesjoy/pkg/utils v0.0.0-20261214055642-c8e52d45dfa8 // indirect
	github.com/creasty/defaults v1.8.0 // indirect
	github.com/kr/pretty v0.3.1 // indirect
	github.com/mitchellh/mapstructure v1.5.0 // indirect
	github.com/pelletier/go-toml/v2 v2.4.3 // indirect
	github.com/rogpeppe/go-internal v1.14.1 // indirect
	go.opentelemetry.io/otel v1.47.0 // indirect
	go.opentelemetry.io/otel/trace v1.47.0 // indirect
	gopkg.in/check.v1 v1.0.0-20201130134442-10cb98267c6c // indirect
	gopkg.in/yaml.v3 v3.0.1 // indirect
)
