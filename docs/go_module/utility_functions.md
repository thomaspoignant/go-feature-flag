# Utility functions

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
