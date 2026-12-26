package desktop

import (
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/service"
)

func TestTransferLimits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var pieces transfers
		half := make([]byte, service.MaxUpload/2+1)
		if _, whole, err := pieces.add("big", half, true); whole || err != nil {
			t.Fatalf("first half: %v, %v", whole, err)
		}
		if _, _, err := pieces.add("big", half, true); apperr.KindOf(err) != apperr.TooLarge {
			t.Errorf("a file over the limit: %v", err)
		}
		if len(pieces.open) != 0 {
			t.Error("the refused file was kept")
		}

		for i := range transfersMax {
			if _, _, err := pieces.add(strconv.Itoa(i), []byte("x"), true); err != nil {
				t.Fatal(err)
			}
		}
		if _, _, err := pieces.add("one more", []byte("x"), true); apperr.KindOf(err) != apperr.Invalid {
			t.Errorf("too many files: %v", err)
		}
		// The page went away in the middle of them.
		time.Sleep(transferIdle + time.Second)
		if data, whole, err := pieces.add("one more", []byte("x"), false); string(data) != "x" || !whole || err != nil {
			t.Errorf("after the others were given up: %q, %v, %v", data, whole, err)
		}
		if len(pieces.open) != 0 {
			t.Errorf("%d transfers left", len(pieces.open))
		}
	})
}
