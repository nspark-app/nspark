//go:build integration && nsgotest

package runtime

import (
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
)

func TestSessionExposesSecureRandomBytesToOrdinaryPlugins(t *testing.T) {
	code := compileSessionSource(t, `import { mount, signal, Text, host } from "nsgo";
const result = signal("waiting");
mount(() => <Text testID="random-result">{result()}</Text>);
(async () => {
  try {
    const response = await host.call("plugin.random.bytes", {version: 1, length: 32});
    const values = response.bytes;
    if (response.version !== 1 || values.length !== 32 || values.every(value => value === values[0])) throw new Error("invalid random response");
    result.set("secure:" + values.length);
  } catch (error) { result.set("failed:" + error.message); }
})();`)
	store, record, _ := sessionFixture(t, code, nil)
	session := newFixtureSession(t, t.Context(), store, record)
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		node, err := session.Mount(cx)
		if err != nil {
			panic(err)
		}
		return node
	})
	app.WaitUntil(5*time.Second, func() bool { return app.Find("id:random-result").Text != "waiting" })
	if got := app.Find("id:random-result").Text; got != "secure:32" {
		t.Fatalf("secure random Host API result = %q", got)
	}
	session.Close()
	app.Settle()
	select {
	case <-session.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("session did not release its secure random bridge")
	}
}
