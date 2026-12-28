package airquality

import "testing"

func TestParse(t *testing.T) {
	// As printed by a camera, 2026-12-28.
	const out = "value: \n    tvoc: 183\n    eco2: 672\n    aqi: good\n    temperature: 38\n    humidity: 19\n"
	if got, err := parse(out); err != nil || got != (Air{Quality: "good", ECO2: 672, TVOC: 183}) {
		t.Errorf("%+v %v", got, err)
	}
	for _, bad := range []string{"", "value:\n", "value:\n tvoc: 1\n eco2: 2\n aqi: ?\n", "value:\n tvoc: x\n eco2: 2\n aqi: good\n"} {
		if got, err := parse(bad); err == nil {
			t.Errorf("%q read as %+v", bad, got)
		}
	}
}
