package sdk

// CreatedMarker is the file a plugin writes inside a directory it created for
// DevEx setup, such as a framework clone. `devex undo` removes such a
// directory only while this marker still matches what the plugin wrote.
const CreatedMarker = ".devex-created"

// CreatedMarkerContent is CreatedMarker's content for a directory created at
// revision.
func CreatedMarkerContent(revision string) string {
	return "created by devex setup\nrevision: " + revision + "\n"
}
