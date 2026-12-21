package flag

// constructMetadata is the internal generic func used to enhance model.VariationResult adding
// the targeting.rule's name (from configuration) to the Metadata.
// That way, it is possible to see when a targeting rule is match during the evaluation process.
// flagMetadata is modified: it must be a map owned by the caller, such as the copy returned by GetMetadata.
func constructMetadata(
	flagMetadata map[string]any, ruleName *string) map[string]any {
	if ruleName == nil || *ruleName == "" {
		return flagMetadata
	}
	if flagMetadata == nil {
		flagMetadata = make(map[string]any)
	}
	flagMetadata["evaluatedRuleName"] = *ruleName
	return flagMetadata
}
