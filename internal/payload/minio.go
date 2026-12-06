package payload

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"regexp"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// Mesmo alfabeto do host no pattern de dataref do contrato: bucket fora dele
// geraria evento que o schema recusa, melhor falhar na subida.
var bucketRe = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*$`)

type minioStore struct {
	c      *minio.Client
	bucket string
}

// NewMinio não cria o bucket (o manifesto do lab-infra cria); bucket ausente
// aparece como erro no Put. Nenhum erro daqui inclui a chave secreta.
func NewMinio(endpoint, accessKey, secretKey, bucket string, secure bool) (Store, error) {
	if endpoint == "" {
		return nil, errors.New("payload: endpoint vazio")
	}
	if !bucketRe.MatchString(bucket) {
		return nil, fmt.Errorf("payload: bucket %q inválido (minúsculas, dígitos, '.' e '-')", bucket)
	}
	c, err := minio.New(endpoint, &minio.Options{
		Creds:  credentials.NewStaticV4(accessKey, secretKey, ""),
		Secure: secure,
	})
	if err != nil {
		return nil, fmt.Errorf("payload: cliente minio: %w", err)
	}
	return &minioStore{c: c, bucket: bucket}, nil
}

func (s *minioStore) Put(ctx context.Context, key string, body []byte) error {
	_, err := s.c.PutObject(ctx, s.bucket, key, bytes.NewReader(body), int64(len(body)),
		minio.PutObjectOptions{ContentType: "application/json"})
	return err
}
