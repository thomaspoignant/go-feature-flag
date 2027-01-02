# Utility functions

## Read flag definitions from the cache[​](#read-flag-definitions-from-the-cache "Direct link to Read flag definitions from the cache")

Use `GetFlagDefinitions` to read the flag configurations currently stored in the cache. This is the API for config inspection, listing, and export. The package-level function uses the default client. Clients created with `ffclient.New` expose the same method.

```
flags, err := ffclient.GetFlagDefinitions()

if err != nil {

    return err

}

fmt.Println(len(flags))
```

`GetFlagsFromCache` and `GetFlagsFromCacheWithContext` still return the same definitions and are deprecated.

## Read flags for evaluation[​](#read-flags-for-evaluation "Direct link to Read flags for evaluation")

Use `GetAllFlagsForEvaluation` to read each flag and its [direct parents](https://gofeatureflag.org/docs/configure_flag/flag-dependencies.md) from the same cache snapshot. The `Parents` map implements `flag.ParentLookup`, so you can pass it directly to `ValueWithParents`.

This example sets the SDK default for [`express-payment`](https://gofeatureflag.org/docs/configure_flag/flag-dependencies.md#define-a-dependency) to `false`. If `new-checkout` does not serve the `enabled` variation, `ValueWithParents` returns that default.

```
flags, err := client.GetAllFlagsForEvaluation()

if err != nil {

    return err

}



const flagKey = "express-payment"

child, ok := flags[flagKey]

if !ok {

    return fmt.Errorf("flag %q not found", flagKey)

}



flagCtx := flag.Context{DefaultSdkValue: false}

value, details := child.Flag.ValueWithParents(flagKey, evaluationCtx, flagCtx, child.Parents)

fmt.Println(value, details.Reason)
```

If you already have a `map[string]*flag.InternalFlag`, use `flag.Parents[*flag.InternalFlag](parents)` to provide the lookup without copying the map. For a `map[string]flag.Flag`, use `flag.Parents[flag.Flag](parents)`.

## Read a flag's configured metadata[​](#read-a-flags-configured-metadata "Direct link to Read a flag's configured metadata")

Use `GetFlagMetadata` to look up one flag in the local cache without evaluating its rules. It works for disabled flags as well. The package-level function uses the default client. Clients created with `ffclient.New` expose the same method.

```
metadata, err := ffclient.GetFlagMetadata("checkout")

if err != nil {

    return err

}

if owner, ok := metadata["owner"].(string); ok {

    fmt.Println(owner)

}
```

If the flag exists and its `metadata` is omitted or set to `{}`, the function returns an empty map and a nil error. A missing flag or an unavailable cache returns an error. You can modify the returned map and its nested values independently of the cached flag.
