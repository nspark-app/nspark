package runtime

import (
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/tsx/pkg"
)

const (
	// EntryInfoMethod 返回本次打开的功能入口 code；只读自身身份，不涉及其他能力。
	EntryInfoMethod = "plugin.entry"
)

type entryInfo struct {
	Code   string            `json:"code"`
	Params map[string]string `json:"params,omitempty"`
}

// newEntryHost 为声明了多入口且本次以具体 code 打开的插件提供最小 Host。
// 只注册 plugin.entry 一个只读方法；其余 Host 能力仍然不可达。
func newEntryHost(code string, params map[string]string) (*core.Host, *pkg.Capabilities) {
	host := core.NewHost()
	host.Handle(EntryInfoMethod, func(call *core.HostCall) {
		call.Resolve(entryInfo{Code: code, Params: params})
	})

	return host, &pkg.Capabilities{Host: []string{EntryInfoMethod}}
}
