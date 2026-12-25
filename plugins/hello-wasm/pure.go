package main

import "encoding/json"

func handleHello(argsJSON string) string {
	name := "World"

	if argsJSON != "" {
		var args map[string]any
		if err := json.Unmarshal([]byte(argsJSON), &args); err == nil {
			if n, ok := args["name"].(string); ok && n != "" {
				name = n
			}
		}
	}

	result := map[string]any{
		"message": "Hello from WASM, " + name + "!",
		"runtime": "tinygo-wasm",
	}
	data, _ := json.Marshal(result)
	return string(data)
}

func handleWidget() string {
	html := `<div class="hello-wasm-widget"><p class="text-lg font-semibold">🦀 Hello from WASM!</p><p class="text-sm text-gray-500">This widget runs in a sandboxed WASM module.</p></div>`
	result := map[string]string{"html": html}
	data, _ := json.Marshal(result)
	return string(data)
}

func handleHealthPing() string {
	data, _ := json.Marshal(map[string]any{
		"status":  "ok",
		"runtime": "tinygo-wasm",
		"version": "1.0.0",
	})
	return string(data)
}
