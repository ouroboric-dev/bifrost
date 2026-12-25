// SPDX-License-Identifier: AGPL-3.0-only

package beads

import (
	"testing"

	"github.com/ouroboric-dev/gungnir"
)

func TestHandleInvalid(t *testing.T) {
	for _, tc := range []struct {
		req gungnir.TrackerRequest
		msg string
	}{
		{gungnir.TrackerRequest{Version: 3, Op: gungnir.TrackerOpDescribe}, "the request has version 3; this adapter speaks versions 1 and 2"},
		{gungnir.TrackerRequest{Version: 1, Op: "frob"}, "the op frob is not known"},
	} {
		ans := Handle(tc.req)
		if ans.Error == nil || ans.Error.Kind != gungnir.TrackerErrorInvalid || ans.Error.Message != tc.msg {
			t.Errorf("%+v: got %+v", tc.req, ans.Error)
		}
		if ans.Version != 1 || ans.Op != tc.req.Op {
			t.Errorf("answer header %d %q", ans.Version, ans.Op)
		}
	}
}

func TestHandleNoScope(t *testing.T) {
	for _, op := range []gungnir.TrackerOp{gungnir.TrackerOpGet, gungnir.TrackerOpList, gungnir.TrackerOpAdd, gungnir.TrackerOpUpdate, gungnir.TrackerOpDelete} {
		for _, target := range []*gungnir.TrackerTarget{nil, {}} {
			ans := Handle(gungnir.TrackerRequest{Version: 1, Op: op, Target: target})
			if ans.Error == nil || ans.Error.Kind != gungnir.TrackerErrorInvalid || ans.Error.Message != "the request has no target.scope" {
				t.Errorf("%s: got %+v", op, ans.Error)
			}
		}
	}
}
