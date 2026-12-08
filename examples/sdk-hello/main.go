// Command sdk-hello is a minimal third-party consumer of the public RelayBot
// SDK. It builds and runs without the host repository, workspace file or any
// adapter: the module is resolved from the published tag sdk/v0.1.0.
package main

import (
	"fmt"

	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
)

func main() {
	fmt.Printf("RelayBot SDK protocol: %s\n", protocol.Version)

	segments := channel.TextSegments("hello from a third-party module")
	for i, segment := range segments {
		fmt.Printf("segment %d: type=%s text=%q\n", i, segment.Type, segment.Text)
	}
}
