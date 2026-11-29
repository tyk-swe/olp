package release

func PluginColumn(alias string) string {
	return "(SELECT pl.manifest FROM olp.plugins pl WHERE " + alias + ".configuration->>'kind'='plugin' AND pl.digest=" + alias + ".configuration->>'profile_revision')"
}
