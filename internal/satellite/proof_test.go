package satellite

import "testing"

func TestExchange(t *testing.T) {
	key, other := Key{1}, Key{2}
	var hub Challenges
	keys := []Key{other, key}
	body := []byte(`{"human":true}`)

	// First contact: the hub gives a challenge.
	_, auth := NewExchange(key, "", body)
	_, c1, ok := hub.Check(keys, auth, body)
	if ok || c1 == "" {
		t.Fatalf("without a challenge: %v %q", ok, c1)
	}
	if _, again, _ := hub.Check(keys, auth, body); again != c1 {
		t.Error("a refused announce changed the challenge")
	}

	sat, auth := NewExchange(key, c1, body)
	if _, _, ok := hub.Check(keys, auth, []byte(`{"human":false}`)); ok {
		t.Error("another body accepted")
	}
	e, c2, ok := hub.Check(keys, auth, body)
	if !ok || e.Key() != key || c2 == "" || c2 == c1 {
		t.Fatalf("announce: %v %v %q", ok, e.Key(), c2)
	}
	if _, _, ok := hub.Check(keys, auth, body); ok {
		t.Error("the same announce accepted twice")
	}

	// The answer.
	answer := []byte(`{"name":"Garage"}`)
	proof := e.Prove(answer)
	if !sat.FromHub(proof, answer) {
		t.Error("the hub's answer refused")
	}
	if sat.FromHub(proof, []byte(`{"name":"x"}`)) || sat.FromHub("", answer) {
		t.Error("an answer the hub did not make accepted")
	}
	if later, _ := NewExchange(key, c2, body); later.FromHub(proof, answer) {
		t.Error("the answer to another announce accepted")
	}

	// Strangers.
	_, auth = NewExchange(Key{3}, c2, body)
	if _, c, ok := hub.Check(keys, auth, body); ok || c != "" {
		t.Errorf("unknown key: %v %q", ok, c)
	}
	for _, auth := range []string{"", "Bearer " + key.String(), "OpenQiara", "OpenQiara a b c d"} {
		if _, c, ok := hub.Check(keys, auth, body); ok || c != "" {
			t.Errorf("%q: %v %q", auth, ok, c)
		}
	}
}
