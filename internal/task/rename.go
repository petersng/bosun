package task

// Rename records a task's display name, or clears it when empty, and answers
// any pending topic suggestion. It writes through Update so concurrent
// writers keep their own fields.
func Rename(dir, name string) (*File, error) {
	clean, err := CleanName(name)
	if err != nil {
		return nil, err
	}
	return Update(dir, func(f *File) {
		f.Name = clean
		f.SuggestedName = ""
	})
}

// DismissSuggestion drops a pending topic suggestion and remembers it, so the
// same label is not offered again.
func DismissSuggestion(dir string) (*File, error) {
	return Update(dir, func(f *File) {
		if f.SuggestedName != "" {
			f.DismissedName, f.SuggestedName = f.SuggestedName, ""
		}
	})
}

// Label is the user's name for a task, else its automatic title, else "".
func Label(f *File) string {
	switch {
	case f == nil:
		return ""
	case f.Name != "":
		return f.Name
	}
	return f.Title
}

// DisplayName is Label, or slug when the task has none.
func DisplayName(f *File, slug string) string {
	if label := Label(f); label != "" {
		return label
	}
	return slug
}

// NameOf reads the display name of task slug under root, falling back to
// the slug when task.json is unreadable.
func NameOf(root, slug string) string {
	dir, err := TaskDir(root, slug)
	if err != nil {
		return slug
	}
	f, _ := Read(dir)
	return DisplayName(f, slug)
}
