package flag_test

import (
	"testing"
	"time"

	"github.com/thomaspoignant/go-feature-flag/modules/core/ffcontext"
	"github.com/thomaspoignant/go-feature-flag/modules/core/flag"
	"github.com/thomaspoignant/go-feature-flag/modules/core/testutils/testconvert"
)

func BenchmarkScheduled(b *testing.B) {
	mk := func(steps int, at time.Duration) *flag.InternalFlag {
		f := &flag.InternalFlag{
			Variations: &map[string]*any{
				"on":  testconvert.Interface(true),
				"off": testconvert.Interface(false),
			},
			DefaultRule: &flag.Rule{VariationResult: testconvert.String("on")},
		}
		if steps > 0 {
			s := make([]flag.ScheduledStep, steps)
			for i := range s {
				s[i] = flag.ScheduledStep{
					Date: testconvert.Time(time.Now().Add(at)),
					InternalFlag: flag.InternalFlag{
						DefaultRule: &flag.Rule{VariationResult: testconvert.String("on")},
					},
				}
			}
			f.Scheduled = &s
		}
		return f
	}
	ctx := ffcontext.NewEvaluationContext("user-key")
	for _, c := range []struct {
		name string
		f    *flag.InternalFlag
	}{
		{"no_schedule", mk(0, 0)},
		{"1_step_future", mk(1, 24*time.Hour)},
		{"1_step_due", mk(1, -time.Hour)},
		{"5_steps_future", mk(5, 24*time.Hour)},
		{"5_steps_due", mk(5, -time.Hour)},
		{"10_steps_future", mk(10, 24*time.Hour)},
		{"10_steps_due", mk(10, -time.Hour)},
	} {
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, d := c.f.Value("f", ctx, flag.Context{DefaultSdkValue: false}); d.Variant != "on" {
					b.Fatal(d)
				}
			}
		})
	}
}
