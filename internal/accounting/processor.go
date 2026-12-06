package accounting

import (
	"context"
	"fmt"

	"github.com/ddkolja/a-elita-go/internal/documents/jobs"
)

// Processor — обёртка над пайплайном распознавания: после успешного
// распознавания создаёт черновик проводки, не ломая сам пайплайн.
type Processor struct {
	Next jobs.Processor
	Acct *Service
}

func (p Processor) Process(ctx context.Context, j jobs.Job) (string, error) {
	outcome, err := p.Next.Process(ctx, j)
	if err != nil || outcome == "error" || outcome == "skipped" {
		return outcome, err
	}
	if _, _, err := p.Acct.DraftFromDocument(ctx, j.TenantID, j.DocumentID); err != nil {
		return outcome, fmt.Errorf("accounting draft: %w", err)
	}
	return outcome, nil
}
