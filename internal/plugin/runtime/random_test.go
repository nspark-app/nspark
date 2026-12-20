package runtime

import "testing"

func TestDecodeRandomBytesRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		data any
		want int
	}{
		{name: "one byte", data: map[string]any{"version": 1, "length": 1}, want: 1},
		{name: "maximum length", data: map[string]any{"version": 1, "length": pluginRandomMaxBytes}, want: pluginRandomMaxBytes},
		{name: "reject wrong version", data: map[string]any{"version": 2, "length": 32}},
		{name: "reject zero length", data: map[string]any{"version": 1, "length": 0}},
		{name: "reject excess length", data: map[string]any{"version": 1, "length": pluginRandomMaxBytes + 1}},
		{name: "reject string length", data: map[string]any{"version": 1, "length": "32"}},
		{name: "reject extra field", data: map[string]any{"version": 1, "length": 32, "seed": "attacker controlled"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			request, err := decodeRandomBytesRequest(tc.data)
			if tc.want == 0 {
				if err == nil {
					t.Fatal("invalid request was accepted")
				}
				return
			}
			if err != nil || request.Length != tc.want || request.Version != pluginRandomVersion {
				t.Fatalf("decoded request = %+v, %v; want version 1 and length %d", request, err, tc.want)
			}
		})
	}
}
