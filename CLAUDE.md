# assure

A test that reads a path outside its own package reads it from a `layout_test.go` constant.

To delete a file, move it under `__to_delete/` (`mkdir -p __to_delete && mv <path> __to_delete/`).
The user empties it.

Before changing Go code, read [CODING_STANDARDS.md](CODING_STANDARDS.md).
