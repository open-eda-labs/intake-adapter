// Pacote dispatch envia workflows ao Argo Server pela API gRPC.
//
// Conferido em argo-workflows/v4@v4.1.6 (Task 1):
//
//	(a) O tipo se chama v1alpha1.SubmitOpts (não SubmitOptions); é o campo
//	    SubmitOptions de workflowpkg.WorkflowSubmitRequest. Tem o campo Name
//	    ("overrides metadata.name"), então a deduplicação por nome
//	    determinístico é viável.
//	(b) apiclient.NewClientFromOptsWithContext(ctx, apiclient.Opts{
//	        ArgoServerOpts: {URL: "host:porta", Secure, InsecureSkipVerify, CACert...},
//	        AuthSupplier:   func() string { return token },
//	    }). URL é host:porta sem esquema; Secure liga TLS; InsecureSkipVerify
//	    vai para tls.GetClientTLSConfig. AuthSupplier é obrigatório (nil dá
//	    erro) e o valor segue como metadata gRPC "authorization", portanto o
//	    token deve vir com o prefixo ("Bearer ...").
//	(c) Colisão de nome: o servidor devolve codes.AlreadyExists
//	    (google.golang.org/grpc/codes, valor 6), via util/grpc/errors.go
//	    (apierr.IsAlreadyExists -> AlreadyExists).
package dispatch

import _ "github.com/argoproj/argo-workflows/v4/pkg/apiclient" // mantém a dependência no go.mod até a Task de dispatch
