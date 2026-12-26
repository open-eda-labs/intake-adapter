package dispatch

import (
	"context"
	"errors"
	"math/rand"
	"net"
	"regexp"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	workflowpkg "github.com/argoproj/argo-workflows/v4/pkg/apiclient/workflow"
	"github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func TestName(t *testing.T) {
	n := Name("triage", "grafana", "abc")
	if len(n) != 47 {
		t.Fatalf("len = %d, quero 47: %q", len(n), n)
	}
	if !regexp.MustCompile(`^[a-z0-9-]+$`).MatchString(n) {
		t.Fatalf("caractere fora de [a-z0-9-]: %q", n)
	}
	if n != Name("triage", "grafana", "abc") {
		t.Fatal("nome instável")
	}
	if n == Name("triage", "grafana", "abd") || n == Name("triage", "grafanb", "abc") {
		t.Fatal("nome não muda com source ou id")
	}
	if Name("triage", "a", "bc") == Name("triage", "ab", "c") {
		t.Fatal("fronteira entre source e id ambígua")
	}
	// O prefixo diz no Argo qual agente roda; o hash é o mesmo para o mesmo evento.
	if c := Name("ci-fix", "grafana", "abc"); c != "ci-fix-"+n[len("triage-"):] {
		t.Fatalf("prefixo: %q", c)
	}
}

func TestFakeDuplicata(t *testing.T) {
	f := NewFake(0, 1)
	ctx := context.Background()
	if err := f.Submit(ctx, "n1", map[string]string{"k": "v"}); err != nil {
		t.Fatal(err)
	}
	if err := f.Submit(ctx, "n1", map[string]string{"k": "outro"}); !errors.Is(err, ErrAlreadyExists) {
		t.Fatalf("err = %v, quero ErrAlreadyExists", err)
	}
	if got := f.Names(); !slices.Equal(got, []string{"n1"}) {
		t.Fatalf("Names = %v", got)
	}
	if got := f.Params("n1"); got["k"] != "v" {
		t.Fatalf("Params = %v, quero os do primeiro submit", got)
	}
	if f.Params("nenhum") != nil {
		t.Fatal("Params de nome desconhecido deveria ser nil")
	}
}

func TestFakeFailRate(t *testing.T) {
	f := NewFake(1, 1)
	for i := range 10 {
		err := f.Submit(context.Background(), Name("triage", "s", string(rune('a'+i))), nil)
		if err == nil || errors.Is(err, ErrAlreadyExists) {
			t.Fatalf("err = %v, quero falha injetada", err)
		}
	}
	if len(f.Names()) != 0 {
		t.Fatal("falha não deveria registrar nome")
	}
}

func TestFakeFailNext(t *testing.T) {
	f := NewFake(0, 1)
	f.FailNext(2)
	ctx := context.Background()
	for range 2 {
		if err := f.Submit(ctx, "n", nil); err == nil || errors.Is(err, ErrAlreadyExists) {
			t.Fatalf("err = %v, quero falha injetada", err)
		}
	}
	if err := f.Submit(ctx, "n", nil); err != nil {
		t.Fatalf("terceiro submit: %v", err)
	}
}

func TestFakeConcorrente(t *testing.T) {
	f := NewFake(0, 1)
	var ok atomic.Int32
	var wg sync.WaitGroup
	for range 100 {
		wg.Go(func() {
			if f.Submit(context.Background(), "mesmo", nil) == nil {
				ok.Add(1)
			}
		})
	}
	wg.Wait()
	if ok.Load() != 1 {
		t.Fatalf("sucessos = %d, quero 1", ok.Load())
	}
}

type wfClient struct {
	workflowpkg.WorkflowServiceClient
	req  *workflowpkg.WorkflowSubmitRequest
	auth []string
	err  error
}

func (c *wfClient) SubmitWorkflow(ctx context.Context, in *workflowpkg.WorkflowSubmitRequest, _ ...grpc.CallOption) (*v1alpha1.Workflow, error) {
	c.req = in
	md, _ := metadata.FromOutgoingContext(ctx)
	c.auth = md.Get("authorization")
	return &v1alpha1.Workflow{}, c.err
}

func TestArgoSubmit(t *testing.T) {
	cfg := ArgoConfig{Server: "argo:2746", Token: "tok", Namespace: "argo", Template: "alert-triage"}
	c := &wfClient{}
	a := newArgo(cfg, c)
	if err := a.Submit(context.Background(), "triage-x", map[string]string{"b": "2", "a": "1=1"}); err != nil {
		t.Fatal(err)
	}
	r := c.req
	if r.Namespace != "argo" || r.ResourceKind != "WorkflowTemplate" || r.ResourceName != "alert-triage" {
		t.Fatalf("req = %+v", r)
	}
	if r.SubmitOptions == nil || r.SubmitOptions.Name != "triage-x" {
		t.Fatalf("SubmitOptions = %+v", r.SubmitOptions)
	}
	if !slices.Equal(r.SubmitOptions.Parameters, []string{"a=1=1", "b=2"}) {
		t.Fatalf("Parameters = %v", r.SubmitOptions.Parameters)
	}
	if !slices.Equal(c.auth, []string{"Bearer tok"}) {
		t.Fatalf("authorization = %v", c.auth)
	}
}

func TestArgoErros(t *testing.T) {
	cfg := ArgoConfig{Server: "argo:2746", Token: "tok", Namespace: "argo", Template: "t"}
	c := &wfClient{err: status.Error(codes.AlreadyExists, "existe")}
	if err := newArgo(cfg, c).Submit(context.Background(), "n", nil); !errors.Is(err, ErrAlreadyExists) {
		t.Fatalf("err = %v, quero ErrAlreadyExists", err)
	}
	c.err = status.Error(codes.Unavailable, "fora")
	err := newArgo(cfg, c).Submit(context.Background(), "n", nil)
	if err == nil || errors.Is(err, ErrAlreadyExists) {
		t.Fatalf("err = %v, quero erro comum", err)
	}
}

func TestNewArgoValida(t *testing.T) {
	for _, c := range []ArgoConfig{{Token: "t"}, {Server: "argo:2746"}} {
		if _, err := NewArgo(context.Background(), c); err == nil {
			t.Fatalf("NewArgo(%+v) aceitou config incompleta", c)
		}
	}
	// grpc.NewClient não disca na construção: config completa monta sem rede.
	if d, err := NewArgo(context.Background(), ArgoConfig{Server: "argo:2746", Token: "t", Namespace: "argo", Template: "t"}); err != nil || d == nil {
		t.Fatalf("NewArgo = %v, %v", d, err)
	}
}

// O token nunca pode ir em texto claro: a primeira coisa na conexão tem de ser o
// ClientHello do TLS (0x16), não o preâmbulo HTTP/2.
func TestNewArgoUsesTLS(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	first := make(chan byte, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		b := make([]byte, 1)
		if _, err := conn.Read(b); err == nil {
			first <- b[0]
		}
	}()
	d, err := NewArgo(context.Background(), ArgoConfig{Server: ln.Addr().String(), Token: "t", Namespace: "argo", Template: "t"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = d.Submit(ctx, "n", nil)
	select {
	case b := <-first:
		if b != 0x16 {
			t.Errorf("primeiro byte = %#x, queria 0x16 (TLS)", b)
		}
	default:
		t.Error("nenhuma conexão recebida")
	}
}

// zeroSource faz Float64 devolver exatamente 0, a borda de "sorteio < taxa".
type zeroSource struct{}

func (zeroSource) Int63() int64 { return 0 }
func (zeroSource) Seed(int64)   {}

func TestFakeFailRateZeroNeverFails(t *testing.T) {
	f := NewFake(0, 1)
	f.rnd = rand.New(zeroSource{})
	if err := f.Submit(context.Background(), "n", nil); err != nil {
		t.Fatalf("taxa 0 falhou com sorteio 0: %v", err)
	}
}
