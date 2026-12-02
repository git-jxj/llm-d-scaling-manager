package scaler

import (
	"context"
	"sync"

	pb "github.com/kedacore/keda/v2/pkg/scalers/externalscaler"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"sigs.k8s.io/controller-runtime/pkg/log"
)

// KEDAForcedAbsentRefusal is why the external scaler refuses every call while
// the keda setting forces the path without KEDA (config.KEDAModeAbsent).
const KEDAForcedAbsentRefusal = "the scaling manager runs with keda=absent (LLMSM_KEDA): it observes the labelled " +
	"workloads only and answers no KEDA call; remove this scaler's trigger from the ScaledObject, or set keda to auto"

// refusing answers every call with FailedPrecondition and reason, and never
// reaches a handler: the external scaler on a controller whose keda setting
// forces the path without KEDA (Server.Refuse). A ScaledObject that names
// this scaler is then never registered and never read, so its workload is
// not managed from a KEDA call, and KEDA keeps its own fallback for it.
type refusing struct {
	pb.UnimplementedExternalScalerServer
	reason string
	// logged holds each ScaledObject already logged, namespace/name: the
	// first refusal of each is logged at info, the rest not at all.
	logged sync.Map
}

// serving is what the gRPC server registers for handler: the refusal when
// Refuse is set, else handler behind Admit.
func (s *Server) serving(handler pb.ExternalScalerServer) pb.ExternalScalerServer {
	switch {
	case s.refuser != nil:
		return s.refuser
	case s.Refuse != "":
		// bind without Start (tests): a refuser of its own.
		return &refusing{reason: s.Refuse}
	}
	return withAdmission(handler, s.Admit)
}

// refuse logs ref's first refusal and returns the error every call gets.
func (r *refusing) refuse(ctx context.Context, ref *pb.ScaledObjectRef, call string) error {
	id := ref.GetNamespace() + "/" + ref.GetName()
	if _, seen := r.logged.LoadOrStore(id, struct{}{}); !seen {
		log.FromContext(ctx).WithName("external-scaler").Info("WARNING: KEDA called the external scaler, and the call is refused: "+r.reason,
			"call", call, "namespace", ref.GetNamespace(), "scaledObject", ref.GetName())
	}
	return status.Error(codes.FailedPrecondition, r.reason)
}

func (r *refusing) IsActive(ctx context.Context, ref *pb.ScaledObjectRef) (*pb.IsActiveResponse, error) {
	return nil, r.refuse(ctx, ref, "IsActive")
}

func (r *refusing) StreamIsActive(ref *pb.ScaledObjectRef, stream pb.ExternalScaler_StreamIsActiveServer) error {
	return r.refuse(stream.Context(), ref, "StreamIsActive")
}

func (r *refusing) GetMetricSpec(ctx context.Context, ref *pb.ScaledObjectRef) (*pb.GetMetricSpecResponse, error) {
	return nil, r.refuse(ctx, ref, "GetMetricSpec")
}

func (r *refusing) GetMetrics(ctx context.Context, req *pb.GetMetricsRequest) (*pb.GetMetricsResponse, error) {
	return nil, r.refuse(ctx, req.GetScaledObjectRef(), "GetMetrics")
}
