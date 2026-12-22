package microsoftteamsnotifier

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	goteamsnotify "github.com/atc0005/go-teams-notify/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thomaspoignant/go-feature-flag/modules/core/flag"
	"github.com/thomaspoignant/go-feature-flag/modules/core/testutils/testconvert"
	"github.com/thomaspoignant/go-feature-flag/notifier"
	"github.com/thomaspoignant/go-feature-flag/testutils"
)

func TestMicrosoftTeamsNotifier_Notify(t *testing.T) {
	tests := []struct {
		name         string
		diff         notifier.DiffCache
		roundTripper *mockRoundTripper
		wantErr      assert.ErrorAssertionFunc
		want         string
		webhookURL   string
	}{
		{
			name: "should call webhook and have valid results",
			diff: notifier.DiffCache{
				Added: map[string]flag.Flag{
					"test-flag3": &flag.InternalFlag{
						Rules: &[]flag.Rule{
							{
								Name:  testconvert.String("rule1"),
								Query: testconvert.String("key eq \"random-key\""),
								Percentages: &map[string]float64{
									"False": 95,
									"True":  5,
								},
							},
						},
						Variations: &map[string]*any{
							"Default": testconvert.Interface("default"),
							"False":   testconvert.Interface("false"),
							"True":    testconvert.Interface("test"),
						},
						DefaultRule: &flag.Rule{
							Name:            testconvert.String("defaultRule"),
							VariationResult: testconvert.String("Default"),
						},
						TrackEvents: testconvert.Bool(true),
						Disable:     testconvert.Bool(false),
						Version:     testconvert.String("1.1"),
						Metadata:    &map[string]any{notifier.UpdatedByMetadataKey: "jane"},
					},
				},
				Deleted: map[string]flag.Flag{
					"test-flag": &flag.InternalFlag{
						Rules: &[]flag.Rule{
							{
								Name:  testconvert.String("rule1"),
								Query: testconvert.String("key eq \"random-key\""),
								Percentages: &map[string]float64{
									"False": 0,
									"True":  100,
								},
							},
						},
						Variations: &map[string]*any{
							"Default": testconvert.Interface(false),
							"False":   testconvert.Interface(false),
							"True":    testconvert.Interface(true),
						},
						Metadata: &map[string]any{notifier.UpdatedByMetadataKey: "jane"},
						DefaultRule: &flag.Rule{
							Name:            testconvert.String("defaultRule"),
							VariationResult: testconvert.String("Default"),
						},
					},
				},
				Updated: map[string]notifier.DiffUpdated{
					"test-flag2": {
						Before: &flag.InternalFlag{
							Variations: &map[string]*any{
								"Default": testconvert.Interface(false),
								"False":   testconvert.Interface(false),
								"True":    testconvert.Interface(true),
							},
							DefaultRule: &flag.Rule{
								Name: testconvert.String("defaultRule"),
								Percentages: &map[string]float64{
									"False": 0,
									"True":  100,
								},
							},
							Metadata: &map[string]any{notifier.UpdatedByMetadataKey: "john"},
							Experimentation: &flag.ExperimentationRollout{
								Start: testconvert.Time(time.Unix(1095379400, 0).UTC()),
								End:   testconvert.Time(time.Unix(1095371000, 0).UTC()),
							},
						},
						After: &flag.InternalFlag{
							Variations: &map[string]*any{
								"Default": testconvert.Interface(true),
								"False":   testconvert.Interface(false),
								"True":    testconvert.Interface(true),
							},
							Rules: &[]flag.Rule{
								{
									Name:  testconvert.String("rule1"),
									Query: testconvert.String("key eq \"not-a-ke\""),
									Percentages: &map[string]float64{
										"False": 20,
										"True":  80,
									},
								},
							},
							DefaultRule: &flag.Rule{
								Name:            testconvert.String("defaultRule"),
								VariationResult: testconvert.String("Default"),
							},
							Disable:     testconvert.Bool(true),
							TrackEvents: testconvert.Bool(false),
							Version:     testconvert.String("1.1"),
							Metadata:    &map[string]any{notifier.UpdatedByMetadataKey: "jane"},
						},
					},
				},
			},
			roundTripper: newMockRoundTripper(http.StatusAccepted),
			wantErr:      assert.NoError,
			want:         "./testdata/should_call_webhook_and_have_valid_results.json",
			webhookURL:   "https://prod-22.francecentral.logic.azure.com:443/workflows/XXXXXX/triggers/manual/paths/invoke?api-version=2016-06-01&sp=%2Ftriggers%2Fmanual%2Frun&sv=1.0&sig=XXX",
		},
		{
			name:         "should err if http code is superior to 399",
			roundTripper: newMockRoundTripper(http.StatusBadRequest),
			wantErr:      assert.Error,
			webhookURL:   "https://prod-22.francecentral.logic.azure.com:443/workflows/XXXXXX/triggers/manual/paths/invoke?api-version=2016-06-01&sp=%2Ftriggers%2Fmanual%2Frun&sv=1.0&sig=XXX",
		},
		{
			name:         "missing microsoft teams url",
			diff:         notifier.DiffCache{},
			roundTripper: newMockRoundTripper(http.StatusAccepted),
			wantErr:      assert.Error,
		},
		{
			name:         "invalid microsoft teams url",
			diff:         notifier.DiffCache{},
			roundTripper: newMockRoundTripper(http.StatusAccepted),
			wantErr:      assert.Error,
			webhookURL:   "https://{}}/workflows/XXXXXX/triggers/manual/paths/invoke?api-version=2016-06-01&sp=%2Ftriggers%2Fmanual%2Frun&sv=1.0&sig=XXX",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mstClient := goteamsnotify.NewTeamsClient()
			if tt.roundTripper != nil {
				mstClient.SetHTTPClient(&http.Client{Transport: tt.roundTripper})
			}

			n := &Notifier{
				MicrosoftTeamsWebhookURL: tt.webhookURL,
				teamsClient:              mstClient,
			}

			err := n.Notify(tt.diff)
			tt.wantErr(t, err)

			if err != nil {
				return
			}

			hostname, _ := os.Hostname()
			wantBody, err := os.ReadFile(tt.want)
			require.NoError(t, err)
			assert.JSONEq(
				t,
				strings.ReplaceAll(string(wantBody), "{{hostname}}", hostname),
				tt.roundTripper.requestBody,
			)
		})
	}
}

func TestMicrosoftTeamsNotifier_Notify_errorWithoutWebhookURL(t *testing.T) {
	for _, webhookURL := range []string{
		"https://prod-22.francecentral.logic.azure.com:443/workflows/XXXXXX/triggers/manual/paths/invoke?sig=SECRET",
		"https://{}}/workflows/XXXXXX/triggers/manual/paths/invoke?sig=SECRET",
		"https://example.com/webhook/SECRET",
	} {
		mstClient := goteamsnotify.NewTeamsClient()
		mstClient.SetHTTPClient(&http.Client{Transport: testutils.FailingRoundTripper{}})
		n := &Notifier{
			MicrosoftTeamsWebhookURL: webhookURL,
			teamsClient:              mstClient,
		}
		err := n.Notify(notifier.DiffCache{})
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "SECRET")
	}
}

func newMockRoundTripper(status int) *mockRoundTripper {
	return &mockRoundTripper{
		response: &http.Response{
			StatusCode: status,
			Body:       nil,
		},
	}
}

type mockRoundTripper struct {
	response    *http.Response
	requestBody string
}

func (rt *mockRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	rt.requestBody = string(body)
	req.Body = io.NopCloser(bytes.NewBuffer(body))
	return rt.response, nil
}

// otherFlag is a flag.Flag that DescribeChanges cannot describe.
type otherFlag struct{ flag.Flag }

func TestConvertToMicrosoftTeamsMessage_diffError(t *testing.T) {
	broken := otherFlag{}
	msg := convertToMicrosoftTeamsMessage(notifier.DiffCache{
		Updated: map[string]notifier.DiffUpdated{"test-flag": {Before: broken, After: broken}},
	})
	assert.Contains(t, msg, notifier.ChangesUnavailable+": impossible to describe changes")
}
