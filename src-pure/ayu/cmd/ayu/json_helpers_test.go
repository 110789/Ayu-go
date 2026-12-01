package main

import "ayu/internal/store"

func readJSONFile(path string, v any) error {
	return store.ReadJSON(path, v)
}

func writeJSONFile(path string, v any) error {
	return store.WriteJSON(path, v)
}
