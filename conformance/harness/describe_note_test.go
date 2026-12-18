package harness

import "testing"

// TestDescribeObservation_note 验证观测说明会附上用例作者写的备注：http 和 file 观测有备注时加在后面，
// 没有备注时和以前完全一样，hook 和 cli 观测不带备注。
func TestDescribeObservation_note(t *testing.T) {
	req := encodedHTTPReq{method: "GET", target: "/index/api/x"}
	cases := []struct {
		name string
		obs  observation
		want string
	}{
		{"http有备注", httpObs{req: req, note: "style/get"}, "http GET /index/api/x（style/get）"},
		{"http无备注", httpObs{req: req}, "http GET /index/api/x"},
		{"file有备注", fileObs{path: "/a/b", note: "配置文件"}, "file /a/b（配置文件）"},
		{"file无备注", fileObs{path: "/a/b"}, "file /a/b"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := describeObservation(tc.obs); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}
