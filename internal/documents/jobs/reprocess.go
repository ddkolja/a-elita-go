package jobs

import "context"

// ReprocessAll — `cmd/worker -reprocess-all` (фаза 4.14): поставить job 'full' для каждого
// document_records, у которого нет extraction для ТЕКУЩЕГО sha256 оригинала (ensureWhere).
// Идемпотентно: существующие queued/running/done job'ы не дублируются (ON CONFLICT DO NOTHING),
// поэтому повторный запуск или рестарт воркера посреди очереди ничего не теряет и не делает дважды.
// Возвращает число вновь созданных job'ов.
func (q *Queue) ReprocessAll(ctx context.Context) (int, error) { return q.Ensure(ctx) }
