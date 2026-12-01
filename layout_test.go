package assureplugin_test

// Each repo holding this plugin keeps its own copy; scripts/sync-fork.sh never overwrites it.
const (
	marketplacePath = ".claude-plugin/marketplace.json"
	pluginSource    = "./plugin"
	pluginName      = "assure"
	workflowsDir    = ".github/workflows"
)
