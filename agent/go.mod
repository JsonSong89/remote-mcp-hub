module github.com/JsonSong89/remote-mcp-hub/agent

go 1.20

require (
	github.com/BurntSushi/toml v1.4.0
	github.com/JsonSong89/remote-mcp-hub/protocol v0.0.0
	github.com/gorilla/websocket v1.5.3
)

replace github.com/JsonSong89/remote-mcp-hub/protocol => ../protocol
