// Package gatehouseplugin serves Gatehouse plugin interface v1 extension
// points from a Go executable. Gatehouse starts the executable as a child
// process and talks to it over gRPC using the hashicorp/go-plugin
// handshake below (Gatehouse SPEC 3.6).
package gatehouseplugin

import (
	"context"

	goplugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/yiyiSmallti/precinct-dovetail/sdk/gatehouse-plugin-go/gatehousev1"
)

// Handshake must match Gatehouse's.
var Handshake = goplugin.HandshakeConfig{
	ProtocolVersion:  1,
	MagicCookieKey:   "GATEHOUSE_PLUGIN",
	MagicCookieValue: "4c1f0b5e-precinct-gatehouse",
}

// Plugin set keys (the `kind` in Gatehouse's plugins[] config).
const (
	KindAuthPolicy = "auth_policy"
	KindAuditSink  = "audit_sink"
)

type (
	RequestMeta    = pb.RequestMeta
	GatewayContext = pb.GatewayContext
	ByoApi         = pb.ByoApi
	Budget         = pb.Budget
)

// Unauthenticated: Gatehouse answers 401.
func Unauthenticated(msg string) error { return status.Error(codes.Unauthenticated, msg) }

// Forbidden: Gatehouse answers 403.
func Forbidden(msg string) error { return status.Error(codes.PermissionDenied, msg) }

// Unavailable: Gatehouse answers 503 (org mode fails closed).
func Unavailable(msg string) error { return status.Error(codes.Unavailable, msg) }

// AuthPolicy resolves a gateway token into a tenant context.
type AuthPolicy interface {
	Resolve(ctx context.Context, token string, meta *RequestMeta) (*GatewayContext, error)
}

// AuditSink receives batches of Gatehouse audit records (JSON objects).
type AuditSink interface {
	Write(ctx context.Context, records [][]byte) (accepted int, err error)
}

type policyPlugin struct {
	goplugin.NetRPCUnsupportedPlugin
	impl AuthPolicy
}

func (p *policyPlugin) GRPCServer(_ *goplugin.GRPCBroker, s *grpc.Server) error {
	pb.RegisterAuthPolicyServer(s, &policyServer{impl: p.impl})
	return nil
}

func (p *policyPlugin) GRPCClient(context.Context, *goplugin.GRPCBroker, *grpc.ClientConn) (any, error) {
	return nil, status.Error(codes.Unimplemented, "plugin side only")
}

type policyServer struct {
	pb.UnimplementedAuthPolicyServer
	impl AuthPolicy
}

func (s *policyServer) Resolve(ctx context.Context, r *pb.ResolveRequest) (*pb.GatewayContext, error) {
	return s.impl.Resolve(ctx, r.GetToken(), r.GetRequestMeta())
}

type auditPlugin struct {
	goplugin.NetRPCUnsupportedPlugin
	impl AuditSink
}

func (p *auditPlugin) GRPCServer(_ *goplugin.GRPCBroker, s *grpc.Server) error {
	pb.RegisterAuditSinkServer(s, &auditServer{impl: p.impl})
	return nil
}

func (p *auditPlugin) GRPCClient(context.Context, *goplugin.GRPCBroker, *grpc.ClientConn) (any, error) {
	return nil, status.Error(codes.Unimplemented, "plugin side only")
}

type auditServer struct {
	pb.UnimplementedAuditSinkServer
	impl AuditSink
}

func (s *auditServer) Write(ctx context.Context, r *pb.AuditWriteRequest) (*pb.AuditWriteResponse, error) {
	n, err := s.impl.Write(ctx, r.GetRecordsJson())
	if err != nil {
		return nil, err
	}
	return &pb.AuditWriteResponse{Accepted: int32(n)}, nil
}

// Set lists the extension points to serve; nil entries are skipped.
type Set struct {
	AuthPolicy AuthPolicy
	AuditSink  AuditSink
}

// Serve blocks serving set; call it from main.
func Serve(set Set) {
	ps := goplugin.PluginSet{}
	if set.AuthPolicy != nil {
		ps[KindAuthPolicy] = &policyPlugin{impl: set.AuthPolicy}
	}
	if set.AuditSink != nil {
		ps[KindAuditSink] = &auditPlugin{impl: set.AuditSink}
	}
	goplugin.Serve(&goplugin.ServeConfig{HandshakeConfig: Handshake, Plugins: ps, GRPCServer: goplugin.DefaultGRPCServer})
}
