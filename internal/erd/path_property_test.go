package erd

import (
	"fmt"
	"reflect"
	"testing"
)

func BenchmarkPathChain(b *testing.B) {
	for _, n := range []int{10, 100, 1000, 5000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			m := Model{}
			last := "0"
			for i := 1; i <= n; i++ {
				next := fmt.Sprint(i)
				m.Relations = append(m.Relations, Relation{From: last, To: next, Source: SourceDeclared})
				last = next
			}
			for b.Loop() {
				steps, err := m.Path("0", last, true)
				if err != nil || len(steps) != n {
					b.Fatal(len(steps), err)
				}
			}
		})
	}
}

// Every edge of K4 is absent, inferred or declared. Enumerate simple
// paths independently of BFS, including graphs with cycles and ties.
func TestShortestPathsExhaustive(t *testing.T) {
	for code := range 729 {
		m := Model{}
		x := code
		for _, pair := range []string{"ab", "ac", "ad", "bc", "bd", "cd"} {
			if x%3 != 0 {
				src := SourceDeclared
				if x%3 == 1 {
					src = SourceInferred
				}
				m.Relations = append(m.Relations, Relation{From: pair[:1], To: pair[1:], Source: src})
			}
			x /= 3
		}
		for _, only := range []bool{false, true} {
			want := map[string]bool{}
			shortest := 5
			for _, path := range []string{"ad", "abd", "acd", "abcd", "acbd"} {
				if len(path) > shortest {
					continue
				}
				valid := true
				for i := 1; i < len(path); i++ {
					a, b := path[i-1:i], path[i:i+1]
					if a > b {
						a, b = b, a
					}
					found := false
					for _, r := range m.Relations {
						if r.From == a && r.To == b && (!only || r.Source == SourceDeclared) {
							found = true
						}
					}
					valid = valid && found
				}
				if valid {
					shortest = len(path)
					want[path] = true
				}
			}
			paths, err := m.AllPaths("a", "d", only, 0)
			first, firstErr := m.Path("a", "d", only)
			if (err != nil) != (len(want) == 0) || (firstErr != nil) != (len(want) == 0) || len(paths) != len(want) {
				t.Fatalf("graph %d declaredOnly=%v: got %d paths, %v, %v; want %v", code, only, len(paths), err, firstErr, want)
			}
			if len(paths) > 0 && !reflect.DeepEqual(paths[0], first) {
				t.Fatalf("graph %d: unstable first path", code)
			}
			for _, path := range paths {
				key := "a"
				for _, step := range path {
					if step.From != key[len(key)-1:] {
						t.Fatalf("graph %d: disconnected step %v", code, step)
					}
					key += step.To
				}
				if !want[key] {
					t.Fatalf("graph %d: unexpected path %q", code, key)
				}
				delete(want, key)
			}
		}
	}
}

func TestCompositePairIdentity(t *testing.T) {
	const tables = "Table source {\n a int\n b int\n}\nTable destination {\n x int\n y int\n}\n"
	const first = "Ref: source.(a,b) > destination.(x,y)\n"
	for ref, want := range map[string]int{
		"source.(b,a) > destination.(y,x)": 1,
		"destination.(y,x) < source.(b,a)": 1,
		"source.(a,b) > destination.(y,x)": 2,
		"destination.(x,y) < source.(b,a)": 2,
	} {
		m := ParseDBML("test", "schema.dbml", tables+first+"Ref: "+ref+"\n")
		if len(m.Errors) > 0 || len(m.Relations) != want {
			t.Fatalf("%s: %v, %v", ref, m.Relations, m.Errors)
		}
		paths, err := m.AllPaths("source", "destination", true, 0)
		if err != nil || len(paths) != want {
			t.Fatalf("%s: %v %v", ref, paths, err)
		}
	}
}
