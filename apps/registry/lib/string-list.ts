// The SQL contract allows NULL lists and elements. Registry list fields
// are always arrays of strings on the wire.
export function stringList(
	values: readonly (string | null)[] | null | undefined,
): string[] {
	return values?.filter((value): value is string => value !== null) ?? [];
}
