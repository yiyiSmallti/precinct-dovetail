# gatehouse-plugin-go

Go wrapper of the Gatehouse plugin interface v1 (hashicorp/go-plugin over gRPC), written from Gatehouse's public protocol rather than its source.

- `gatehousev1/*.proto` are copies of `precinct-gatehouse/plugin/proto/gatehousev1/{policy,audit}.proto` with only `go_package` changed; the `*.pb.go` files are generated from them (`protoc --go_out=. --go-grpc_out=.` with `paths=source_relative`). When Gatehouse adds RPCs or fields within v1, copy the protos again and regenerate.
- The handshake (`GATEHOUSE_PLUGIN` magic cookie, protocol version 1, gRPC only) must match Gatehouse SPEC 3.6.
- This package covers the extension points Dovetail plugins use: AuthPolicy and AuditSink. Add other kinds (detector, hooks, provider) the same way when a plugin needs them: copy their protos and regenerate.
