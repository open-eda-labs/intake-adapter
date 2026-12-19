package dispatch

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/argoproj/argo-workflows/v4/pkg/apiclient"
	workflowpkg "github.com/argoproj/argo-workflows/v4/pkg/apiclient/workflow"
	"github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

type ArgoConfig struct {
	Server, Token, Namespace, Template string
	InsecureSkipVerify                 bool
}

type argo struct {
	cfg    ArgoConfig
	client workflowpkg.WorkflowServiceClient
}

// NewArgo conecta ao Argo Server por gRPC com TLS (o padrão do Argo Server).
func NewArgo(ctx context.Context, c ArgoConfig) (Dispatcher, error) {
	// Server vazio faria o cliente cair no modo kube API, longe do Argo Server.
	if c.Server == "" {
		return nil, errors.New("dispatch: endereço do Argo Server vazio")
	}
	// Token vazio omite o cabeçalho e o servidor só responderia Unauthenticated.
	if c.Token == "" {
		return nil, errors.New("dispatch: token do Argo vazio")
	}
	_, cl, err := apiclient.NewClientFromOptsWithContext(ctx, apiclient.Opts{
		ArgoServerOpts: apiclient.ArgoServerOpts{URL: c.Server, Secure: true, InsecureSkipVerify: c.InsecureSkipVerify},
		AuthSupplier:   func() string { return "Bearer " + c.Token },
	})
	if err != nil {
		return nil, fmt.Errorf("dispatch: cliente do Argo: %w", err)
	}
	return newArgo(c, cl.NewWorkflowServiceClient(ctx)), nil
}

func newArgo(c ArgoConfig, client workflowpkg.WorkflowServiceClient) *argo {
	return &argo{cfg: c, client: client}
}

func (a *argo) Submit(ctx context.Context, name string, params map[string]string) error {
	ps := make([]string, 0, len(params))
	for _, k := range slices.Sorted(maps.Keys(params)) {
		ps = append(ps, k+"="+params[k])
	}
	// O cliente põe o token num contexto próprio; aqui ele precisa seguir no ctx de cada chamada.
	ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+a.cfg.Token)
	_, err := a.client.SubmitWorkflow(ctx, &workflowpkg.WorkflowSubmitRequest{
		Namespace:     a.cfg.Namespace,
		ResourceKind:  "WorkflowTemplate",
		ResourceName:  a.cfg.Template,
		SubmitOptions: &v1alpha1.SubmitOpts{Name: name, Parameters: ps},
	})
	if status.Code(err) == codes.AlreadyExists {
		return fmt.Errorf("%w: %s", ErrAlreadyExists, name)
	}
	if err != nil {
		return fmt.Errorf("dispatch: submit %s: %w", name, err)
	}
	return nil
}
