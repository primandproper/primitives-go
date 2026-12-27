package http

import (
	"net/http"
	"strconv"
	"testing"

	httperrors "github.com/primandproper/primitives-go/v3/errors/http"

	"github.com/shoenig/test"
)

func TestRecordable(T *testing.T) {
	T.Parallel()

	for status, expected := range map[int]bool{
		http.StatusOK:                        true,
		http.StatusBadRequest:                true,
		http.StatusConflict:                  true,
		httperrors.StatusClientClosedRequest: false,
		http.StatusInternalServerError:       false,
		http.StatusGatewayTimeout:            false,
	} {
		T.Run(strconv.Itoa(status), func(t *testing.T) {
			t.Parallel()

			test.EqOp(t, expected, Recordable(&Response{StatusCode: status}), test.Sprintf("status %d", status))
		})
	}
}
