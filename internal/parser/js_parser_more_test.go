package parser

import "testing"

func symbolTypes(result *ParseResult) map[string]string {
	types := make(map[string]string)
	for _, symbol := range result.Symbols {
		types[symbol.Name] = symbol.Type
	}
	return types
}

func contains(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

func TestJSParserRealWorldModule(t *testing.T) {
	source := `import {
  useState,
  useEffect,
} from "react";
import "./styles.css";
const legacy = require('./legacy');

/* block comment
   function notReal() {}
*/
export interface User { id: string }
export type Role = "admin" | "user";
export const fetchUser = async (id: string): Promise<User> => {
  const local = 1;
  return api.get(id);
};
export default function App() {
  return null;
}
export abstract class Service {
  private cache = new Map();
  constructor(private http: Http) {}
  async load(id: string): Promise<User> {
    if (id) {
      return this.http.get(id);
    }
  }
  static create() {
    return new Service();
  }
  handleClick = async (event) => {
    this.load(event.id);
  };
}
function helper() {}
const lazy = () => import("./lazy");
export { helper, legacy as oldThing };
module.exports.extra = 1;
`
	result, err := NewJSParser().ParseSource("app.tsx", []byte(source))
	if err != nil {
		t.Fatal(err)
	}
	for _, imported := range []string{"react", "./styles.css", "./legacy", "./lazy"} {
		if !contains(result.Imports, imported) {
			t.Fatalf("missing import %q in %v", imported, result.Imports)
		}
	}
	types := symbolTypes(result)
	want := map[string]string{
		"User": "interface", "Role": "type", "fetchUser": "function", "App": "function",
		"Service": "class", "load": "method", "create": "method", "constructor": "method", "handleClick": "method",
		"helper": "function", "lazy": "function",
	}
	for name, kind := range want {
		if types[name] != kind {
			t.Fatalf("symbol %s: got %q, want %q (all: %v)", name, types[name], kind, types)
		}
	}
	for _, unwanted := range []string{"notReal", "local", "if"} {
		if _, ok := types[unwanted]; ok {
			t.Fatalf("unexpected symbol %q in %v", unwanted, types)
		}
	}
	for _, exported := range []string{"User", "fetchUser", "App", "Service", "helper", "oldThing", "extra"} {
		if !contains(result.Exports, exported) {
			t.Fatalf("missing export %q in %v", exported, result.Exports)
		}
	}
	if result.Language != "ts" {
		t.Fatalf("language: %s", result.Language)
	}
}
