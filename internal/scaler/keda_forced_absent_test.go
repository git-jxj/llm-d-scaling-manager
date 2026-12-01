package scaler_test

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	pb "github.com/kedacore/keda/v2/pkg/scalers/externalscaler"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/registry"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/scaler"
)

// failingReader fails every read, and counts them: the scaler on a
// controller with keda=absent must not read a ScaledObject at all.
type failingReader struct{ reads atomic.Int32 }

func (r *failingReader) Get(context.Context, client.ObjectKey, client.Object, ...client.GetOption) error {
	r.reads.Add(1)
	return errors.New("read")
}

func (r *failingReader) List(context.Context, client.ObjectList, ...client.ListOption) error {
	r.reads.Add(1)
	return errors.New("list")
}

// With keda=absent (Server.Refuse) every call is refused before it is
// registered or reads anything, whatever Admit would say: a cluster whose
// KEDA serves another autoscaler may still have a ScaledObject naming this
// scaler, and the controller must not take its workload over from it.
var _ = Describe("Server with keda=absent", func() {
	It("refuses every call with FailedPrecondition, registers nothing and reads nothing", func() {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		reg := registry.New(time.Minute)
		reader := &failingReader{}
		var admitted atomic.Int32
		srv := &scaler.Server{Registry: reg, Client: reader, Refuse: scaler.KEDAForcedAbsentRefusal,
			Admit: func(context.Context, string, string) (string, error) { admitted.Add(1); return "", nil }}
		addr, done := startServer(ctx, srv)
		conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
		Expect(err).NotTo(HaveOccurred())
		defer func() { Expect(conn.Close()).To(Succeed()) }()
		cli := pb.NewExternalScalerClient(conn)

		Eventually(whileServing(done, func() error {
			_, err := cli.GetMetricSpec(ctx, ref("chat-decode", nil))
			if status.Code(err) == codes.FailedPrecondition {
				return nil
			}
			return errors.New("not FailedPrecondition yet: " + status.Convert(err).Message())
		}), 5*time.Second).Should(Succeed())
		_, err = cli.GetMetricSpec(ctx, ref("chat-decode", nil))
		Expect(err.Error()).To(ContainSubstring("keda=absent"))
		_, err = cli.IsActive(ctx, ref("chat-decode", nil))
		Expect(status.Code(err)).To(Equal(codes.FailedPrecondition), "IsActive: %v", err)
		_, err = cli.GetMetrics(ctx, &pb.GetMetricsRequest{ScaledObjectRef: ref("chat-decode", nil)})
		Expect(status.Code(err)).To(Equal(codes.FailedPrecondition), "GetMetrics: %v", err)
		stream, err := cli.StreamIsActive(ctx, ref("chat-decode", nil))
		Expect(err).NotTo(HaveOccurred())
		_, err = stream.Recv()
		Expect(status.Code(err)).To(Equal(codes.FailedPrecondition), "StreamIsActive: %v", err)

		Expect(reg.Len()).To(BeZero(), "a refused ScaledObject was registered")
		Expect(reader.reads.Load()).To(BeZero(), "the scaler read through its client")
		Expect(admitted.Load()).To(BeZero(), "Admit was asked: the refusal must come first")
		cancel()
		Eventually(done, 10*time.Second).Should(Receive(BeNil()))
	})
})
