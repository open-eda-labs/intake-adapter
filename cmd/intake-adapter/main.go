// Comando intake-adapter: recebe o webhook do Grafana e despacha no Argo.
// Toda a configuração vem de variáveis de ambiente (ver loadConfig).
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/open-eda-labs/intake-adapter/internal/audit"
	"github.com/open-eda-labs/intake-adapter/internal/dispatch"
	"github.com/open-eda-labs/intake-adapter/internal/limits"
	"github.com/open-eda-labs/intake-adapter/internal/payload"
	"github.com/open-eda-labs/intake-adapter/internal/server"
	"github.com/open-eda-labs/intake-adapter/internal/verify"
)

type config struct {
	addr, sigHeader, tsHeader, instance, killFile, auditFile string
	secret                                                   []byte
	requireTS                                                bool
	maxBody                                                  int64
	maxInflight, dailyCap                                    int
	argo                                                     dispatch.ArgoConfig
	minioEndpoint, minioAccess, minioSecret, bucket          string
	minioSecure                                              bool
}

// loadConfig nunca põe valor de variável secreta numa mensagem de erro.
func loadConfig(getenv func(string) string) (config, error) {
	var errs []error
	str := func(k, def string) string {
		if v := getenv(k); v != "" {
			return v
		}
		return def
	}
	required := func(k string) string {
		v := getenv(k)
		if v == "" {
			errs = append(errs, fmt.Errorf("%s é obrigatória e está vazia", k))
		}
		return v
	}
	boolean := func(k string, def bool) bool {
		v := getenv(k)
		if v == "" {
			return def
		}
		b, err := strconv.ParseBool(v)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s=%q não é booleano (true ou false)", k, v))
		}
		return b
	}
	positive := func(k string, def int64) int64 {
		v := getenv(k)
		if v == "" {
			return def
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 {
			errs = append(errs, fmt.Errorf("%s=%q precisa ser inteiro positivo", k, v))
		}
		return n
	}
	c := config{
		addr: str("INTAKE_ADDR", ":8080"),
		// cabeçalhos do HMAC do contact point de webhook do Grafana; não verificado na versão do lab
		sigHeader: str("INTAKE_SIG_HEADER", "X-Grafana-Alerting-Signature"),
		tsHeader:  str("INTAKE_TS_HEADER", "X-Grafana-Alerting-Timestamp"),
		requireTS: boolean("INTAKE_REQUIRE_TIMESTAMP", true),
		instance:  str("INTAKE_INSTANCE", "lab"),
		maxBody:   positive("INTAKE_MAX_BODY", 262144),
		// int64 cabe em int: o alvo é 64 bits
		maxInflight: int(positive("INTAKE_MAX_INFLIGHT", 16)),
		dailyCap:    int(positive("INTAKE_DAILY_CAP", 5000)),
		killFile:    str("INTAKE_KILL_FILE", "/etc/intake/flags/kill"),
		auditFile:   getenv("INTAKE_AUDIT_FILE"),
		secret:      []byte(required("INTAKE_SECRET")),
		argo: dispatch.ArgoConfig{
			Server: required("INTAKE_ARGO_SERVER"), Token: required("INTAKE_ARGO_TOKEN"),
			Namespace: str("INTAKE_NAMESPACE", "argo"), Template: str("INTAKE_TEMPLATE", "alert-triage"),
			InsecureSkipVerify: boolean("INTAKE_ARGO_INSECURE", false),
		},
		minioEndpoint: required("MINIO_ENDPOINT"),
		minioAccess:   required("MINIO_ACCESS_KEY"),
		minioSecret:   required("MINIO_SECRET_KEY"),
		bucket:        str("MINIO_BUCKET", "alert-payloads"),
		minioSecure:   boolean("MINIO_SECURE", true),
	}
	return c, errors.Join(errs...)
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "intake-adapter:", err)
		os.Exit(1)
	}
}

func run() error {
	c, err := loadConfig(os.Getenv)
	if err != nil {
		return fmt.Errorf("configuração inválida:\n%w", err)
	}
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))

	// contexto próprio: o sinal de parada não pode cortar despachos em voo durante o Shutdown
	disp, err := dispatch.NewArgo(context.Background(), c.argo)
	if err != nil {
		return err
	}
	store, err := payload.NewMinio(c.minioEndpoint, c.minioAccess, c.minioSecret, c.bucket, c.minioSecure)
	if err != nil {
		return err
	}
	log := audit.New(os.Stdout)
	if c.auditFile != "" {
		if log, err = audit.Open(c.auditFile); err != nil {
			return fmt.Errorf("auditoria: %w", err)
		}
		defer log.Close()
	}

	srv := &http.Server{
		Addr: c.addr,
		Handler: server.New(server.Deps{
			Verify:    verify.Config{Secret: c.secret, RequireTimestamp: c.requireTS, Window: 5 * time.Minute},
			SigHeader: c.sigHeader, TsHeader: c.tsHeader, MaxBody: c.maxBody,
			Instance: c.instance, Bucket: c.bucket,
			Dispatcher: disp, Store: store,
			Sem: limits.NewSemaphore(c.maxInflight), Cap: limits.NewDailyCap(c.dailyCap, time.Now),
			Kill: limits.KillSwitch(c.killFile), Audit: log, Logger: logger,
		}),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	if !c.requireTS {
		logger.Warn("INTAKE_REQUIRE_TIMESTAMP=false: assinatura só do corpo, sem janela contra replay")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	logger.Info("ouvindo", "addr", c.addr)
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	logger.Info("parando")
	sctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return srv.Shutdown(sctx)
}
