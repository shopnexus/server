package domain

// WebSource is the command a turn searches the web with, in its sandbox,
// when its agent has web search: web search query="…".
const WebSource = "web"

const (
	// MaxWebResults is how many results a search gives the model.
	MaxWebResults = 8
	// MaxWebQuery is the longest query, in characters.
	MaxWebQuery = 400
)
