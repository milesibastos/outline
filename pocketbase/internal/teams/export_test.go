package teams

// SetDockerHubTags points installation.info at another tags URL and
// returns a function that restores it.
func SetDockerHubTags(url string) func() {
	old := dockerHubTags
	dockerHubTags = url
	return func() { dockerHubTags = old }
}
