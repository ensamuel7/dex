package checker

import "testing"

func TestArrowLambdaInfersReturnType(t *testing.T) {
	mustCheckGeneric(t, `
	struct Count {
		n: int
	}
	fn load(n: int): Count {
		return Count { n: n }
	}
	fn start<T>(work: fn(): T): T {
		return work()
	}
	fn all<T>(work: (fn(): T)[]): T[] {
		return []
	}
	fn main(): void {
		let f: fn(int): int = fn(x: int) => x * 2
		let c: Count = start(fn() => load(1))
		let cs: Count[] = all([fn() => load(1), fn() => load(2)])
		let log: string[] = []
		let v: fn(): void = fn() => log.push("x")
	}`)
}

func TestArrowLambdaTypeMismatch(t *testing.T) {
	mustFailGeneric(t, `
	fn main(): void {
		let f: fn(): string = fn() => 1
	}`, "fn(): int")
	mustFailGeneric(t, `
	fn main(): void {
		let f = fn() => null
	}`, "cannot infer a lambda's return type from null")
	mustFailGeneric(t, `
	fn all<T>(work: (fn(): T)[]): T[] {
		return []
	}
	fn main(): void {
		let xs = all([fn() => 1, fn() => "a"])
	}`, "expected fn(): int, got fn(): string")
}
