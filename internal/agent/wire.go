package agent

import (
	"context"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

const (
	// maxStateBytes is the largest desired state the agent takes. gRPC's own
	// limit of 4 MiB is less than a few apps' config files can add up to.
	maxStateBytes = 32 << 20
	// maxReportBytes is the largest status report the agent sends, safely
	// under the 4 MiB slipd takes.
	maxReportBytes = 3 << 20
)

// textOnly makes sure that what the agent sends can be sent. Messages carry
// what programs wrote, and one byte that is not UTF-8 has the whole message
// refused, with all else that is in it.
func textOnly(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	if m, ok := req.(proto.Message); ok {
		if _, err := proto.Marshal(m); err != nil {
			m = proto.Clone(m)
			trimText(m.ProtoReflect(), 0)
			req = m
		}
	}
	return invoker(ctx, method, req, reply, cc, opts...)
}

// fitReport returns a message that is no larger than max, if it can be made
// so by leaving out the beginning of the longest texts in it, which are output
// and logs. One that is too large would be refused, and the next one too, as
// nothing in it gets settled.
func fitReport[M proto.Message](m M, max int) M {
	if proto.Size(m) <= max {
		return m
	}
	m = proto.Clone(m).(M)
	for keep := 128 << 10; keep >= 1<<10 && proto.Size(m) > max; keep /= 2 {
		trimText(m.ProtoReflect(), keep)
	}
	return m
}

// trimText replaces what is not UTF-8 in every text of a message, and keeps
// the last max bytes of each, if max is not 0.
func trimText(m protoreflect.Message, max int) {
	text := func(v protoreflect.Value) protoreflect.Value {
		s := strings.ToValidUTF8(v.String(), "\uFFFD")
		if max > 0 && len(s) > max {
			s = strings.ToValidUTF8(s[len(s)-max:], "")
		}
		return protoreflect.ValueOfString(s)
	}
	m.Range(func(f protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		isText, isMessage := f.Kind() == protoreflect.StringKind, f.Message() != nil
		switch {
		case f.IsMap():
			from, to := v.Map(), m.NewField(f)
			from.Range(func(k protoreflect.MapKey, v protoreflect.Value) bool {
				if f.MapKey().Kind() == protoreflect.StringKind {
					k = text(k.Value()).MapKey()
				}
				if f.MapValue().Kind() == protoreflect.StringKind {
					v = text(v)
				} else if f.MapValue().Message() != nil {
					trimText(v.Message(), max)
				}
				to.Map().Set(k, v)
				return true
			})
			m.Set(f, to)
		case f.IsList() && (isText || isMessage):
			for i, l := 0, v.List(); i < l.Len(); i++ {
				if isText {
					l.Set(i, text(l.Get(i)))
				} else {
					trimText(l.Get(i).Message(), max)
				}
			}
		case isText:
			m.Set(f, text(v))
		case isMessage && !f.IsList():
			trimText(v.Message(), max)
		}
		return true
	})
}
