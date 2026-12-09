package requestctx

import (
	"context"
	"net/netip"
)

type key uint8

const (
	idKey key = iota
	clientIPKey
)

func WithID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, idKey, id)
}

func ID(ctx context.Context) string {
	id, _ := ctx.Value(idKey).(string)
	return id
}

func WithClientIP(ctx context.Context, ip netip.Addr) context.Context {
	return context.WithValue(ctx, clientIPKey, ip)
}

func ClientIP(ctx context.Context) (netip.Addr, bool) {
	ip, ok := ctx.Value(clientIPKey).(netip.Addr)
	return ip, ok && ip.IsValid() && ip.Zone() == ""
}
