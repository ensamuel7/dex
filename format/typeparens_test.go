package format

import "testing"

// Parentheses stay where they put a [] or ? on a function type, go where they
// group nothing, and the result formats to itself.
func TestFunctionTypeGroups(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "needed before [] and ?",
			in:   "struct S {\n    hooks:( fn(): void )[]\n    format: (fn(int): string) ?\n}\n",
			want: "struct S {\n    hooks: (fn(): void)[]\n    format: (fn(int): string)?\n}\n",
		},
		{
			name: "a generic parameter",
			in:   "fn all<T>(work:(fn(): T)[]): T[] {\n    return []\n}\n",
			want: "fn all<T>(work: (fn(): T)[]): T[] {\n    return []\n}\n",
		},
		{
			name: "redundant around a parameter and a return type",
			in:   "fn mk(f: (fn(): int)): (fn(): int) {\n    return f\n}\n",
			want: "fn mk(f: fn(): int): fn(): int {\n    return f\n}\n",
		},
		{
			name: "nested: a function type's own parameter list is not a group",
			in:   "fn g(f: (fn((fn(): int)): int)): void {}\n",
			want: "fn g(f: fn(fn(): int): int): void {}\n",
		},
		{
			name: "inside a function type's return, kept where it is needed",
			in:   "fn g(f: fn(): (fn(): int)[], h: (fn(): (fn(): int))[]): void {}\n",
			want: "fn g(f: fn(): (fn(): int)[], h: (fn(): fn(): int)[]): void {}\n",
		},
		{
			name: "a let and an alias",
			in:   "type W = (fn(): int)\n\nfn main(): void {\n    let x: (fn(): int)? = null\n    let y: (fn(): int) = f\n}\n",
			want: "type W = fn(): int\n\nfn main(): void {\n    let x: (fn(): int)? = null\n    let y: fn(): int = f\n}\n",
		},
		{
			name: "a lambda in parentheses is an expression and is left alone",
			in:   "fn main(): void {\n    let y = (fn(): int { return 1 })()\n    let z = (a + b) * c\n}\n",
			want: "fn main(): void {\n    let y = (fn(): int {\n        return 1\n    })()\n    let z = (a + b) * c\n}\n",
		},
		{
			name: "a lambda's return type inside an array literal is not a slice",
			in:   "fn main(): void {\n    let w = all([fn(): int { return 1 }])\n}\n",
			want: "fn main(): void {\n    let w = all([fn(): int {\n        return 1\n    }])\n}\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := format(t, tc.in)
			if got != tc.want {
				t.Fatalf("got:\n%s\nwant:\n%s", got, tc.want)
			}
			if again := format(t, got); again != got {
				t.Fatalf("not idempotent:\n%s\nbecame:\n%s", got, again)
			}
		})
	}
}

// A slice is still tight, including one whose bound is a call.
func TestSliceColonAfterCall(t *testing.T) {
	in := "fn main(): void {\n    let s = a[f(x) : g(y)]\n}\n"
	want := "fn main(): void {\n    let s = a[f(x):g(y)]\n}\n"
	if got := format(t, in); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

// `fn(...) => expr` stays on one line when it fits, and an array of them breaks
// one per line when it does not.
func TestArrowLambdaLayout(t *testing.T) {
	cases := []struct{ in, want string }{
		{
			in:   "fn main(): void {\n    let f = fn(x:int)=>x*2\n    let p = fn()=>Point { x: 1 }\n}\n",
			want: "fn main(): void {\n    let f = fn(x: int) => x * 2\n    let p = fn() => Point { x: 1 }\n}\n",
		},
		{
			in: "fn main(): void {\n    let ys = concurrency.all([fn() => Analytics.totalsForTheWholeRangeOfThings(range, filters), fn() => Analytics.somethingElseEntirely(range, other)])\n}\n",
			want: "fn main(): void {\n    let ys = concurrency.all([\n" +
				"        fn() => Analytics.totalsForTheWholeRangeOfThings(range, filters),\n" +
				"        fn() => Analytics.somethingElseEntirely(range, other)\n    ])\n}\n",
		},
	}
	for _, tc := range cases {
		got := format(t, tc.in)
		if got != tc.want {
			t.Fatalf("got:\n%s\nwant:\n%s", got, tc.want)
		}
		if again := format(t, got); again != got {
			t.Fatalf("not idempotent:\n%s", again)
		}
	}
}
