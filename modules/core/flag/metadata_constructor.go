package flag

import "maps"

// constructMetadataRule is the internal generic func used to enhance model.VariationResult adding
// the targeting.rule's name (from configuration) to the Metadata.
// That way, it is possible to see when a targeting rule is match during the evaluation process.
// flagMetadata is modified: it must be a map owned by the caller, such as the copy returned by GetMetadata.
func constructMetadataRule(
	flagMetadata map[string]any, ruleName *string) map[string]any {
	if ruleName == nil || *ruleName == "" {
		return flagMetadata
	}
	return constructMetadata(flagMetadata, map[string]any{
		"evaluatedRuleName": *ruleName,
	})
}

// constructMetadata is the internal generic func used to enhance a map adding the thingsToAdd map.
// flagMetadata is modified: it must be a map owned by the caller, such as the copy returned by GetMetadata.
func constructMetadata(
	flagMetadata map[string]any, thingsToAdd map[string]any) map[string]any {
	if flagMetadata == nil {
		flagMetadata = make(map[string]any, len(thingsToAdd))
	}
	maps.Copy(flagMetadata, thingsToAdd)
	return flagMetadata
}
