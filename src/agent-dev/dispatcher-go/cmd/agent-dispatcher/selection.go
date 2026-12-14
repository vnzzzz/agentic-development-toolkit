package main

import "regexp"

// Local configuration values are argv data, never arbitrary CLI options or
// a TOML expression. The installed CLI decides supported model/effort pairs.
var modelNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/\[\]-]{0,127}$`)
var effortNameRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

func validAgentSelection(model, effort string) bool {
	return (model == "" || modelNameRE.MatchString(model)) &&
		(effort == "" || effortNameRE.MatchString(effort))
}

func validLanguage(language string) bool {
	return language == "" || language == "en" || language == "ja"
}

func effectiveLanguage(language string) string {
	if language == "" {
		return "en"
	}
	return language
}

func tr(language, en, ja string) string {
	if language == "ja" {
		return ja
	}
	return en
}

func reportLanguage(language string) string {
	return tr(language, "Use English for collaboration and the final report. Preserve code, identifiers, commands, and original evidence; do not translate source artifacts unless requested.", "作業中の対話と最終報告は日本語で行うこと。コード、識別子、コマンド、証跡原文は保持し、明示指示のない成果物の翻訳は行わない。")
}
