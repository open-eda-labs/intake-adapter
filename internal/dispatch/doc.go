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
//	    vai para tls.GetClientTLSConfig, que só é chamado com Secure=true.
//	    Com URL preenchida, AuthSupplier é obrigatório (nil dá erro) e o
//	    valor segue literal como metadata gRPC "authorization", portanto o
//	    token deve vir com o prefixo ("Bearer ..."). Token vazio omite o
//	    cabeçalho e o servidor responde Unauthenticated. URL vazia faz o
//	    cliente falar direto com a API do Kubernetes.
//	(c) Colisão de nome: o servidor devolve codes.AlreadyExists
//	    (google.golang.org/grpc/codes, valor 6), via util/grpc/errors.go
//	    (apierr.IsAlreadyExists -> AlreadyExists).
package dispatch
