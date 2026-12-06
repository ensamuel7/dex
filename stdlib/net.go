package stdlib

import (
	_ "embed"

	"github.com/ensamuel7/dex/ast"
)

//go:embed cruntime/net.c
var netRuntime string

func init() {
	Register(&Module{
		Name: "net",
		Funcs: map[string]FuncDef{
			"resolve": {
				Params:     []ast.Type{ast.TypeString},
				ParamNames: []string{"host"},
				ReturnType: ast.TypeArrayString,
				CName:      "dex_net_resolve",
				Doc:        "Every address a host name resolves to, IPv4 and IPv6, as text such as \"93.184.215.14\" or \"2606:2800:21f:cb07:6820:80da:af6b:8b2c\"; an address given as the host comes back as it is. Empty when the name does not resolve. To check where a request will go before it is sent, check each address, then pass the one you checked as HttpOptions.connectTo so the request cannot be sent anywhere else.",
			},
		},
		CRuntime: netRuntime,
	})
}
