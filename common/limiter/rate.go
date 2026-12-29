package limiter

import (
	"context"
	"fmt"
	"io"

	"github.com/xtls/xray-core/common"
	"github.com/xtls/xray-core/common/buf"
	"golang.org/x/time/rate"
)

type Writer struct {
	writer  buf.Writer
	limiter *rate.Limiter
	w       io.Writer
}

func (l *Limiter) RateWriter(writer buf.Writer, limiter *rate.Limiter) buf.Writer {
	return &Writer{
		writer:  writer,
		limiter: limiter,
	}
}

func (w *Writer) Close() error {
	return common.Close(w.writer)
}

func (w *Writer) WriteMultiBuffer(mb buf.MultiBuffer) error {
	ctx := context.Background()
	remaining := int(mb.Len())
	burst := w.limiter.Burst()
	if remaining > 0 {
		if burst <= 0 {
			return fmt.Errorf("rate limiter has no burst capacity")
		}
		// WaitN rejects a single request larger than the token bucket. Pace it
		// in burst-sized credits instead of ignoring the error (which turned a
		// slow limit into no limit for large buffers).
		for remaining > 0 {
			credit := remaining
			if credit > burst {
				credit = burst
			}
			if err := w.limiter.WaitN(ctx, credit); err != nil {
				return fmt.Errorf("rate limiter wait: %w", err)
			}
			remaining -= credit
		}
	}
	return w.writer.WriteMultiBuffer(mb)
}
