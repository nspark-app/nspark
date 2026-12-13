package settings

import (
	"context"
	"strings"
	"testing"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/syncdata"
)

type customDataTestRequest struct {
	kind     string
	revision string
	command  syncdata.Command
	alias    syncdata.Alias
	secret   syncdata.Secret
	id       string
	done     func(error)
}

type customDataTestHarness struct {
	app      *nsgotest.App
	surface  *nsgotest.Surface
	requests chan customDataTestRequest
}

func startCustomDataPage(test *testing.T, initial CustomDataState) *customDataTestHarness {
	test.Helper()
	harness := &customDataTestHarness{requests: make(chan customDataTestRequest, 16)}
	harness.app = nsgotest.StartApp(test, func(scope *core.Scope) {
		state := core.NewSignal(scope, &initial)
		options := CustomDataOptions{
			State: func() CustomDataState { return state.Get().Clone() },
			CreateCommand: func(_ context.Context, revision string, command syncdata.Command, done func(error)) {
				harness.requests <- customDataTestRequest{kind: "create-command", revision: revision, command: command, done: done}
			},
			UpdateCommand: func(_ context.Context, revision string, command syncdata.Command, done func(error)) {
				harness.requests <- customDataTestRequest{kind: "update-command", revision: revision, command: command, done: done}
			},
			DeleteCommand: func(_ context.Context, revision, id string, done func(error)) {
				harness.requests <- customDataTestRequest{kind: "delete-command", revision: revision, id: id, done: done}
			},
			CreateAlias: func(_ context.Context, revision string, alias syncdata.Alias, done func(error)) {
				harness.requests <- customDataTestRequest{kind: "create-alias", revision: revision, alias: alias, done: done}
			},
			UpdateAlias: func(_ context.Context, revision string, alias syncdata.Alias, done func(error)) {
				harness.requests <- customDataTestRequest{kind: "update-alias", revision: revision, alias: alias, done: done}
			},
			DeleteAlias: func(_ context.Context, revision, id string, done func(error)) {
				harness.requests <- customDataTestRequest{kind: "delete-alias", revision: revision, id: id, done: done}
			},
			CreateSecret: func(_ context.Context, revision string, secret syncdata.Secret, done func(error)) {
				harness.requests <- customDataTestRequest{kind: "create-secret", revision: revision, secret: secret, done: done}
			},
			UpdateSecret: func(_ context.Context, revision string, secret syncdata.Secret, done func(error)) {
				harness.requests <- customDataTestRequest{kind: "update-secret", revision: revision, secret: secret, done: done}
			},
			DeleteSecret: func(_ context.Context, revision, id string, done func(error)) {
				harness.requests <- customDataTestRequest{kind: "delete-secret", revision: revision, id: id, done: done}
			},
		}
		openSettingsTestContent(test, scope, Content(scope, Options{
			Section:    core.NewSignal(scope, SectionCustomData),
			CustomData: options,
		}))
	}, testDesktopEnvironment())
	harness.surface = settingsTestSurface(test, harness.app)
	return harness
}

func (harness *customDataTestHarness) request(test *testing.T, kind string) customDataTestRequest {
	test.Helper()
	select {
	case request := <-harness.requests:
		if request.kind != kind {
			test.Fatalf("request kind = %q, want %q", request.kind, kind)
		}
		return request
	default:
		test.Fatalf("missing %s request", kind)
		return customDataTestRequest{}
	}
}

func TestCustomDataPageCreatesCommandAndMaskedSecret(t *testing.T) {
	harness := startCustomDataPage(t, CustomDataState{Ready: true, View: syncdata.View{Revision: "revision-1"}})
	surface := harness.surface

	surface.ScrollIntoView("id:app-settings-custom-command-name")
	surface.Type("id:app-settings-custom-command-name", "打开终端")
	surface.Type("id:app-settings-custom-command-trigger", "term")
	surface.Type("id:app-settings-custom-command-action", "wt.exe")
	surface.Press("id:app-settings-custom-command-save")
	commandRequest := harness.request(t, "create-command")
	if commandRequest.revision != "revision-1" || commandRequest.command.ID == "" ||
		commandRequest.command.Name != "打开终端" || commandRequest.command.Trigger != "term" || commandRequest.command.Action != "wt.exe" {
		t.Fatalf("command request = %+v", commandRequest)
	}
	harness.app.Post(func() { commandRequest.done(nil) })
	harness.app.Settle()

	surface.ScrollIntoView("id:app-settings-custom-alias-value")
	surface.Type("id:app-settings-custom-alias-value", "设置")
	surface.Type("id:app-settings-custom-alias-target", "nspark:settings")
	surface.Press("id:app-settings-custom-alias-save")
	aliasRequest := harness.request(t, "create-alias")
	if aliasRequest.revision != "revision-1" || aliasRequest.alias.ID == "" ||
		aliasRequest.alias.Alias != "设置" || aliasRequest.alias.Target != "nspark:settings" {
		t.Fatalf("alias request = %+v", aliasRequest)
	}
	harness.app.Post(func() { aliasRequest.done(nil) })
	harness.app.Settle()

	surface.ScrollIntoView("id:app-settings-custom-secret-value")
	secretInput := surface.Find("id:app-settings-custom-secret-value")
	if !secretInput.Input.Masked {
		t.Fatal("secret input is not masked")
	}
	surface.Type("id:app-settings-custom-secret-value", "private-secret-value")
	surface.Press("id:app-settings-custom-secret-save")
	secretRequest := harness.request(t, "create-secret")
	if secretRequest.revision != "revision-1" || secretRequest.secret.ID == "" ||
		secretRequest.secret.Kind != "token" || secretRequest.secret.Value != "private-secret-value" {
		t.Fatalf("secret request metadata is invalid: %+v", secretRequest.secret)
	}
	if got := surface.Find("id:app-settings-custom-secret-value").Text; got != "" {
		t.Fatalf("secret input retained content after submission: %q", got)
	}
	harness.app.Post(func() { secretRequest.done(nil) })
	harness.app.Settle()
	if got := surface.Find("id:app-settings-custom-data-status").Text; got == "" {
		t.Fatal("secret save did not publish a status")
	}
}

func TestCustomDataPageRequiresDeleteConfirmationAndNeverReadsSecret(t *testing.T) {
	secret := syncdata.SecretMetadata{ID: "existing-token", Kind: "token"}
	harness := startCustomDataPage(t, CustomDataState{
		Ready: true,
		View:  syncdata.View{Revision: "revision-2", Secrets: []syncdata.SecretMetadata{secret}},
	})
	surface := harness.surface
	rowID := "app-settings-custom-secret-" + secret.ID
	if strings.Contains(surface.Find("id:"+rowID).Text, "已启用") {
		t.Fatal("secret row displayed an enable state that is not part of its data model")
	}

	surface.ScrollIntoView("id:" + rowID + "-edit")
	surface.Press("id:" + rowID + "-edit")
	secretInput := surface.Find("id:app-settings-custom-secret-value")
	if !secretInput.Input.Masked || secretInput.Text != "" {
		t.Fatal("editing a secret displayed its previous value")
	}
	surface.Type("id:app-settings-custom-secret-value", "replacement-value")
	surface.Press("id:app-settings-custom-secret-save")
	updateRequest := harness.request(t, "update-secret")
	if updateRequest.secret.ID != secret.ID || updateRequest.secret.Value != "replacement-value" {
		t.Fatal("secret replacement did not preserve identity or capture the new value")
	}
	harness.app.Post(func() { updateRequest.done(nil) })
	harness.app.Settle()

	surface.ScrollIntoView("id:" + rowID + "-delete")
	surface.Press("id:" + rowID + "-delete")
	if len(harness.requests) != 0 {
		t.Fatal("delete was dispatched before confirmation")
	}
	surface.Press("id:" + rowID + "-confirm-delete")
	deleteRequest := harness.request(t, "delete-secret")
	if deleteRequest.id != secret.ID || deleteRequest.revision != "revision-2" {
		t.Fatalf("delete request = %+v", deleteRequest)
	}
	harness.app.Post(func() { deleteRequest.done(nil) })
	harness.app.Settle()
}
