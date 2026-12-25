# ⚙️ Configuration

`go-feature-flag` needs to be initialized to be used.<br /><!-- -->During the initialization you must give a [`ffclient.Config{}`](https://pkg.go.dev/github.com/thomaspoignant/go-feature-flag#Config) configuration object.

[`ffclient.Config{}`](https://pkg.go.dev/github.com/thomaspoignant/go-feature-flag#Config) is the only location where you can put the configuration.

## Configuration fields[​](#configuration-fields "Direct link to Configuration fields")

| Field                             | Description                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                               |
| --------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `Retriever`                       | The configuration retriever you want to use to get your flag file<br />*See [Store your flag file](https://gofeatureflag.org/docs/go_module/store_file.md) for the configuration details*.<br /><br />*This field is optional if `Retrievers`* is configured.                                                                                                                                                                                                                                                                                                                                                                                                             |
| `Retrievers`                      | *(optional)*<br />`Retrievers` is exactly the same thing as `Retriever` but you can configure more than 1 source for your flags.<br />All flags are retrieved in parallel, but we are applying them in the order you provided them *(it means that a flag can be overridden by another flag)*.<br />*See [Store your flag file](https://gofeatureflag.org/docs/go_module/store_file.md) for the configuration details*.<br /><br />*This field is optional if `Retrievers`* is configured.                                                                                                                                                                                |
| `Context`                         | *(optional)*<br />The context used by the retriever.<br />Default: **`context.Background()`**                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                             |
| `Environment`                     | []()*(optional)*<br />The environment the app is running under, can be checked in feature flag rules.<br />Default: `""`                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                  |
| `DataExporter`                    | *(optional)*<br />`DataExporter` defines the method for exporting data on the usage of your flags.<br />*see [export data section](https://gofeatureflag.org/docs/go_module/data_collection.md) for more details*.                                                                                                                                                                                                                                                                                                                                                                                                                                                        |
| `DataExporters`                   | *(optional)*<br />`DataExporters` is exactly the same thing as `DataExporter` but you can configure more than 1 exporter for your variation events.<br />All exporters are flushed in parallel without interdependencies.                                                                                                                                                                                                                                                                                                                                                                                                                                                 |
| `FileFormat`                      | *(optional)*<br />Format of your configuration file. Available formats are `yaml`, `toml` and `json`, if you omit the field it will try to unmarshal the file as a `yaml` file.<br />Default: **`YAML`**                                                                                                                                                                                                                                                                                                                                                                                                                                                                  |
| `LeveledLogger`                   | *(optional)*<br />LeveledLogger is used to log what `go-feature-flag` is doing.<br />It should be a `slog` instance.<br />If no logger is provided the module will not log anything.<br />Default: **No log**                                                                                                                                                                                                                                                                                                                                                                                                                                                             |
| `Notifiers`                       | *(optional)*<br />List of notifiers to call when your flag file has been changed.<br />*See [notifiers section](https://gofeatureflag.org/docs/go_module/notifier.md) for more details*.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                  |
| `PollingInterval`                 | (optional) Duration to wait before refreshing the flags.<br />The minimum polling interval is 1 second.<br />Default: **60 \* time.Second**.<br />If you set a negative value, the polling will be disabled.                                                                                                                                                                                                                                                                                                                                                                                                                                                              |
| `EnablePollingJitter`             | (optional) Set to true if you want to avoid having true periodicity when retrieving your flags. It is useful to avoid having spike on your flag configuration storage in case your application is starting multiple instance at the same time.<br />We ensure a deviation that is maximum ±10% of your polling interval.<br />Default: **false**                                                                                                                                                                                                                                                                                                                          |
| `StartWithRetrieverError`         | *(optional)* If **true**, the SDK will start even if we did not get any flags from the retriever. It will serve only default values until the retriever returns the flags.<br />The init method will not return any error if the flag file is unreachable.<br />Default: **false**                                                                                                                                                                                                                                                                                                                                                                                        |
| `DisableNotifier`                 | *(optional)* Controls when the notifiers are skipped. `"never"` calls them on every change, `"onInit"` skips them when the flags are loaded during initialization, and `"always"` never calls them.<br />Default: **`"never"`**                                                                                                                                                                                                                                                                                                                                                                                                                                           |
| `DisableNotifierOnInit`           | *(deprecated, use `DisableNotifier: "onInit"`)* If **true**, the SDK will not call any notifier when the flags are loaded during initialization. Ignored when `DisableNotifier` is set.<br />Default: **false**                                                                                                                                                                                                                                                                                                                                                                                                                                                           |
| `Offline`                         | *(optional)* If **true**, the SDK will not try to retrieve the flag file and will not export any data. No notifications will be sent either.<br />Default: **false**                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                      |
| `EvaluationContextEnrichment`     | *(optional)* It is a free `map[string]any` field that will be merged with the evaluation context sent during the evaluations. It is useful to add common attributes to all the evaluation, such as a server version, environment, ...All those fields will be included in the custom attributes of the evaluation context.*If in the evaluation context you have a field with the same name, it will be overridden by the `evaluationContextEnrichment`.**If you have a key `env` in your `EvaluationContextEnrichment` and you also have the `Environment` set in your configuration, the `env` key from `EvaluationContextEnrichment` will be ignored.*Default: **nil** |
| `PersistentFlagConfigurationFile` | *(optional)* If set GO Feature Flag will store the flags configuration in this file to be able to serve the flags even if none of the retrievers is available during starting time.<br />By default, the flag configuration is not persisted and stays on the retriever system. By setting a file here, you ensure that GO Feature Flag will always start with a configuration but which can be out-dated.<br /><br />*(example: `/tmp/goff_persist_conf.yaml`)*                                                                                                                                                                                                          |

## Example[​](#example "Direct link to Example")

```
ffclient.Init(ffclient.Config{ 

    PollingInterval: 3 * time.Second,

    LeveledLogger:   slog.Default(),

    Context:         context.Background(),

    Environment:     os.Getenv("MYAPP_ENV"),

    Retriever:       &fileretriever.Retriever{Path: "testdata/flag-config.goff.yaml"},

    FileFormat:      "yaml",

    Notifiers: []notifier.Notifier{

        &webhooknotifier.Notifier{

            EndpointURL: "https://example.com/hook",

            Secret:      "Secret",

            Meta: map[string]string{

                "app.name": "my app",

            },

        },

    },

    DataExporter: ffclient.DataExporter{

        FlushInterval:    10 * time.Second,

        MaxEventInMemory: 1000,

        Exporter: &file.Exporter{

            OutputDir: "/output-data/",

        },

    },

    StartWithRetrieverError: false,

})
```

## Multiple configuration flag files[​](#multiple-configuration-flag-files "Direct link to Multiple configuration flag files")

`go-feature-flag` comes ready to use out of the box by calling the `Init` function and, it will be available everywhere.<br /><!-- -->Since most applications will want to use a single central flag configuration, the package provides this. It is similar to a singleton.

In all the examples above, they demonstrate using `go-feature-flag` in its singleton style approach.

### Working with multiple go-feature-flag[​](#working-with-multiple-go-feature-flag "Direct link to Working with multiple go-feature-flag")

You can also create many `go-feature-flag` clients to use in your application.

Each will have its own unique set of configurations and flags. Each can read from a different config file and from different places.<br /><!-- -->All the functions that `go-feature-flag` package supports are mirrored as methods on a [`GoFeatureFlag`](https://pkg.go.dev/github.com/thomaspoignant/go-feature-flag#GoFeatureFlag).

#### Example[​](#example-1 "Direct link to Example")

Inside a function that returns an error, initialize each client and check the result before using it:

```
x, err := ffclient.New(ffclient.Config{

    Retriever: &httpretriever.Retriever{URL: "http://example.com/flag-config.goff.yaml"},

})

if err != nil {

    return err

}

defer x.Close()



y, err := ffclient.New(ffclient.Config{

    Retriever: &httpretriever.Retriever{URL: "http://example.com/test2.goff.yaml"},

})

if err != nil {

    return err

}

defer y.Close()



user := ffcontext.NewEvaluationContext("user-key")

x.BoolVariation("test-flag", user, false)

y.BoolVariation("test-flag", user, false)



// ...
```

When working with multiple [`GoFeatureFlag`](https://pkg.go.dev/github.com/thomaspoignant/go-feature-flag#GoFeatureFlag), it is up to the user to keep track of different [`GoFeatureFlag`](https://pkg.go.dev/github.com/thomaspoignant/go-feature-flag#GoFeatureFlag) instances.

## Offline mode[​](#offline-mode "Direct link to Offline mode")

In some situations, you might want to stop making remote calls and fall back to default values for your feature flags.<br /><!-- -->For example, if your software is both cloud-hosted and distributed to customers to run on-premise, it might make sense to fall back to defaults when running on-premise.

You can do this by setting `Offline` mode in the client's Config.

## Advanced configuration[​](#advanced-configuration "Direct link to Advanced configuration")

* [Export data from your flag variations](https://gofeatureflag.org/docs/go_module/data_collection.md)
* [Be notified when your flags change](https://gofeatureflag.org/docs/go_module/notifier.md)
