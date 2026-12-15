package flag

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/thomaspoignant/go-feature-flag/modules/core/testutils/testconvert"
)

// TestProgressiveRolloutConcurrentEvaluationNoDataRace ensures that evaluating a
// progressive rollout rule concurrently (as it happens when a single cached flag
// is served to many users at the same time) does not mutate the shared flag
// configuration.
//
// When the end step has no percentage (or an out-of-range one) the evaluation
// used to default it by writing it back into the shared rule, which is a data
// race flagged by `go test -race`.
func TestProgressiveRolloutConcurrentEvaluationNoDataRace(t *testing.T) {
	now := time.Now()
	r := &Rule{
		ProgressiveRollout: &ProgressiveRollout{
			Initial: &ProgressiveRolloutStep{
				Variation: testconvert.String("A"),
				// Initial percentage left unset (0).
				Date: testconvert.Time(now.Add(-1 * time.Second)),
			},
			End: &ProgressiveRolloutStep{
				Variation: testconvert.String("B"),
				// End percentage left unset on purpose: it must default to 100%
				// without mutating the shared rule.
				Date: testconvert.Time(now.Add(1 * time.Second)),
			},
		},
	}

	const goroutines = 50
	var wg sync.WaitGroup
	start := make(chan struct{})
	wg.Add(goroutines)
	for i := 0; i < goroutines; i++ {
		go func() {
			defer wg.Done()
			<-start // release all goroutines at once to maximize contention
			for j := 0; j < 100; j++ {
				variation, err := r.getVariationFromProgressiveRollout(1, now)
				assert.NoError(t, err)
				assert.Equal(t, "B", variation)
			}
		}()
	}
	close(start)
	wg.Wait()
}
