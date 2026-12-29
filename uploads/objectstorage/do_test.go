package objectstorage

import (
	"testing"

	"github.com/primandproper/primitives-go/v3/observability/logging"
	loggingnoop "github.com/primandproper/primitives-go/v3/observability/logging/noop"
	"github.com/primandproper/primitives-go/v3/observability/metrics"
	metricsnoop "github.com/primandproper/primitives-go/v3/observability/metrics/noop"
	"github.com/primandproper/primitives-go/v3/observability/tracing"
	tracingnoop "github.com/primandproper/primitives-go/v3/observability/tracing/noop"
	"github.com/primandproper/primitives-go/v3/uploads"

	"github.com/samber/do/v2"
	"github.com/shoenig/test"
	"github.com/shoenig/test/must"
)

func TestRegisterUploadManager(T *testing.T) {
	T.Parallel()

	T.Run("standard", func(t *testing.T) {
		t.Parallel()

		i := do.New()
		do.ProvideValue(i, t.Context())
		do.ProvideValue[logging.Logger](i, loggingnoop.NewLogger())
		do.ProvideValue[tracing.Provider](i, tracingnoop.NewTracerProvider())
		do.ProvideValue[metrics.Provider](i, metricsnoop.NewMetricsProvider())
		do.ProvideValue(i, &Config{
			BucketName: t.Name(),
			Provider:   MemoryProvider,
		})

		RegisterUploadManager(i)

		uploader, err := do.Invoke[*Uploader](i)
		must.NoError(t, err)
		test.NotNil(t, uploader)

		uploadManager, err := do.Invoke[uploads.UploadManager](i)
		must.NoError(t, err)
		test.NotNil(t, uploadManager)

		// Both registrations hold the one Uploader, so it is shut down twice.
		report := i.ShutdownWithContext(t.Context())
		test.True(t, report.Succeed, test.Sprint(report.Error()))
		test.Error(t, uploader.Delete(t.Context(), "after"))
	})
}
