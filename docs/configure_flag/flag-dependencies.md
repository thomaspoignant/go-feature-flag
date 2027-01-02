# 🔗 Flag dependencies

## Overview[​](#overview "Direct link to Overview")

Some features only make sense when another feature is already available. *For example, there is no point in showing an express payment button to a user who does not have the new checkout page yet.*

The `dependsOn` field links a flag, the **child**, to one or more other flags, its **parents**. The child is evaluated only if every parent serves the variation you expect for the same user. Otherwise the child is considered disabled, and your application receives its default value.

This is useful to:

* **Release features that build on each other**, without copying the targeting rules of the first flag into the others.
* **Have a shared kill switch**: turn off one parent, and all the flags that depend on it are turned off too.

## Define a dependency[​](#define-a-dependency "Direct link to Define a dependency")

Add the `dependsOn` field to the child flag, with the parent and the variation it must serve.

flag-config.goff.yaml

```
new-checkout:

  variations:

    enabled: true

    disabled: false

  targeting:

    - query: beta eq true

      variation: enabled

  defaultRule:

    variation: disabled



express-payment:

  variations:

    enabled: true

    disabled: false

  defaultRule:

    percentage:

      enabled: 50

      disabled: 50

  dependsOn:

    - flag: new-checkout

      variation: enabled
```

With this configuration, only beta users can get the express payment, and only half of them do:

| User                        | `new-checkout` | `express-payment`                            |
| --------------------------- | -------------- | -------------------------------------------- |
| Beta user, in the first 50% | `true`         | `true`                                       |
| Beta user, in the other 50% | `true`         | `false`                                      |
| Any other user              | `false`        | The default value passed by your application |

There is nothing to change in your application, you evaluate `express-payment` like any other flag.

## Format[​](#format "Direct link to Format")

`dependsOn` is a list, and both fields are mandatory for each item:

| Field           | Description                                                                                                                    |
| --------------- | ------------------------------------------------------------------------------------------------------------------------------ |
| **`flag`**      | Name of the parent flag.                                                                                                       |
| **`variation`** | Name of the variation the parent must serve.<br />*This is the **name** of the variation (`enabled`), not its value (`true`).* |

### Depend on several flags[​](#depend-on-several-flags "Direct link to Depend on several flags")

If you list several parents, **all of them** must serve the expected variation.

flag-config.goff.yaml

```
express-payment:

  # ...

  dependsOn:

    - flag: new-checkout

      variation: enabled

    - flag: payment-provider

      variation: stripe
```

It is not possible to accept one parent **or** another, or several variations of the same parent.

**List each parent only once**

A parent serves a single variation to a user, so asking for two variations of the same parent can never match. A flag that lists the same parent twice is invalid and is **not loaded**.

```
dependsOn:

  # ❌ This does not mean "stripe or paypal"

  - flag: payment-provider

    variation: stripe

  - flag: payment-provider

    variation: paypal
```

## How it works[​](#how-it-works "Direct link to How it works")

<!-- -->

1. The parents are checked in the order of the list, and the check stops at the first one that does not match.
2. Each parent is evaluated with the **same evaluation context** as the child, and with its own configuration: targeting rules, percentages, [bucketing key](https://gofeatureflag.org/docs/configure_flag/custom-bucketing.md), [scheduled steps](https://gofeatureflag.org/docs/configure_flag/rollout-strategies/scheduled.md) and [experimentation dates](https://gofeatureflag.org/docs/configure_flag/rollout-strategies/experimentation.md).
3. If all the parents match, the child is evaluated as usual, with its own rules.

When a flag has at least one parent, its evaluation result always has `cacheable=false`, even if the reason is `STATIC`. A parent can serve different variations to different users or change independently of the child.

**Percentages are independent from one flag to another**

The name of the flag is used to split the users, so the 50% of the parent and the 50% of the child are not the same users. If the parent is enabled for 50% of your users and the child for 50% too, about 25% of your users get the child.

### When a requirement is not met[​](#when-a-requirement-is-not-met "Direct link to When a requirement is not met")

The child behaves like a disabled flag:

* The value is the **default value passed by your application**, not the `defaultRule` of the child.
* The reason is `DISABLED` and the variant is `SdkDefault`. *The variant is empty in the responses of the relay proxy that contain several flags, as for any disabled flag.*
* The flag metadata tells you which parent is responsible, and why.

For example, this is what the relay proxy returns for a user who is not a beta user. The `null` value is replaced by your default value in the OpenFeature provider.

```
{

  "key": "express-payment",

  "value": null,

  "reason": "DISABLED",

  "variant": "SdkDefault",

  "metadata": {

    "unmetDependsOnFlagName": "new-checkout",

    "unmetDependsOnReason": "variation not met"

  }

}
```

`unmetDependsOnFlagName` is the name of the first parent that does not match, and `unmetDependsOnReason` is one of:

| Reason              | Description                                                                                                      |
| ------------------- | ---------------------------------------------------------------------------------------------------------------- |
| `variation not met` | The parent serves another variation to this user.                                                                |
| `parent disabled`   | The parent is disabled, or its experimentation is not running.                                                   |
| `parent not found`  | The parent does not exist, or it was not loaded because its configuration is invalid.                            |
| `parent errored`    | The evaluation of the parent failed, for example because the targeting key it needs for a percentage is missing. |

tip

Since your application receives its own default value, always use a default value that is safe when the parent feature is not available.

## Limitations[​](#limitations "Direct link to Limitations")

### Only one level of dependency[​](#only-one-level-of-dependency "Direct link to Only one level of dependency")

A parent cannot have a `dependsOn` itself. If `C` depends on `B` and `B` depends on `A`, then `C` is invalid, even if you also list `A` in `C`.

Keep your dependencies flat instead:

* **`B` and `C` both depend on `A`**, if `C` can work without `B`.
* **`C` depends on `A` and `B`**, if `C` needs both. `B` must not have a `dependsOn`, so `B` is served without checking `A`.

warning

Be careful when you add a `dependsOn` to a flag that is already a parent: all the flags that depend on it become invalid.

### Scheduled steps cannot change the dependencies[​](#scheduled-steps-cannot-change-the-dependencies "Direct link to Scheduled steps cannot change the dependencies")

Define `dependsOn` at the root of the child flag. The same dependencies apply throughout its [scheduled rollout](https://gofeatureflag.org/docs/configure_flag/rollout-strategies/scheduled.md). If a step contains `dependsOn`, validation rejects the flag and reports the step number, even when the step is in the future or the list is empty.

To enable the child on a specific date, schedule the change on the parent.

flag-config.goff.yaml

```
new-checkout:

  variations:

    enabled: true

    disabled: false

  defaultRule:

    variation: disabled

  scheduledRollout:

    - date: 2027-03-01T09:00:00Z

      defaultRule:

        variation: enabled



express-payment:

  variations:

    enabled: true

    disabled: false

  defaultRule:

    variation: enabled

  dependsOn:

    - flag: new-checkout

      variation: enabled
```

### The parents must be in the same flag set[​](#the-parents-must-be-in-the-same-flag-set "Direct link to The parents must be in the same flag set")

The parents can be in another file or come from another [retriever](https://gofeatureflag.org/docs/concepts/retriever.md), but not from another [flag set](https://gofeatureflag.org/docs/concepts/flagset.md).

## Invalid dependencies[​](#invalid-dependencies "Direct link to Invalid dependencies")

If a dependency is invalid, the child is **not loaded**: an error is logged, and evaluating the flag returns the error `FLAG_NOT_FOUND` with the default value of your application. The [linter](https://gofeatureflag.org/docs/tooling/linter.md) reports these errors before you deploy your configuration.

| Configuration                                               | Result                                                                                                                                                   |
| ----------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `flag` or `variation` is missing                            | The child is not loaded.                                                                                                                                 |
| A scheduled step contains `dependsOn`                       | The flag is not loaded. Move `dependsOn` to the root of the flag.                                                                                        |
| The parent does not define this variation                   | The child is not loaded. *Variations added by the scheduled steps of the parent are accepted.*                                                           |
| The parent has a `dependsOn`, or the flag depends on itself | The child is not loaded.                                                                                                                                 |
| The same parent is listed more than once                    | The child is not loaded.                                                                                                                                 |
| The parent does not exist                                   | The child is loaded, but always disabled with the reason `parent not found`. *The linter does not report it, because the parent can be in another file.* |

**Renaming a variation of a parent**

Add the new variation to the parent, update the children, and only then remove the old variation. If you rename it in one step, the children are not loaded until you update them.

## What else to know[​](#what-else-to-know "Direct link to What else to know")

* **Notifications**: changing a parent can turn its children on or off, but the [notification](https://gofeatureflag.org/docs/concepts/notifier.md) only mentions the parent.
* **WebSocket**: the [change message](https://gofeatureflag.org/docs/relay-proxy/relay_proxy_endpoints.md) of the relay proxy also lists the children of the changed flags, so that the connected applications refresh them.
* **Usage data**: evaluating a child does not create an evaluation event for its parents.
* **Monitoring**: the `disabled` label of the [`gofeatureflag_flag_loaded`](https://gofeatureflag.org/docs/relay-proxy/observability.md#loaded-flags) metric takes the parents into account.
* **Go module**: if you evaluate the flags yourself, see how to [read a flag with its parents](https://gofeatureflag.org/docs/go_module/utility_functions.md#read-flags-for-evaluation).

## Compatibility[​](#compatibility "Direct link to Compatibility")

**Update everything that evaluates your flags before using `dependsOn`**

A version of GO Feature Flag that does not support flag dependencies ignores the field, and serves the child without checking its parents.

What you have to update depends on [where your flags are evaluated](https://gofeatureflag.org/docs/concepts/flag-evaluation.md#how-evaluation-is-performed-inside-your-provider):

* **Client providers and remote evaluation**: the relay proxy evaluates the flags, so you only need to update the relay proxy.
* **In-process evaluation**: the provider evaluates the flags inside your application, so you need to update the relay proxy **and** the provider. If your provider does not support flag dependencies yet, use the remote evaluation.

If you limit the flags loaded by an in-process provider (`evaluationFlagList` or equivalent), the parents must be loaded too. The Python provider adds them for you.
