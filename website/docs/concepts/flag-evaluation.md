---
sidebar_position: 10
description: Flag evaluation dynamically determines a feature flag's state at runtime based on context and targeting rules.
---
# 🚥 Flag Evaluation

## Overview
In a feature flag system, flag evaluation is the process of determining the current state _(which variant to use)_ of a feature flag for a given [evaluation context](./evaluation-context.md).

This process happens at runtime, allowing you to dynamically control the behavior of your application without redeploying code.

## What Happens During Evaluation?

The evaluation process typically involves these steps:

1. **Retrieving the Flag Configuration:** The system fetches the configuration for the specific flag being evaluated. This configuration includes information such as the flag's default value, targeting rules, and any other relevant settings.
2. **Contextual Input:** The evaluation receives context about the current request or user. This context can include information like:
   - A targeting key
   - Device type
   - Location
   - Custom attributes
3. **Dependencies Check:** If the flag [depends on other flags](../configure_flag/flag-dependencies.md), the system evaluates them first with the same context. If one of them does not serve the expected variation, the evaluation stops here and the default value of your application is returned.
4. **Rule Evaluation:** The system evaluates the targeting rules defined for the flag against the provided context. These rules determine which users or requests should see the feature enabled (or a specific variant). Common targeting strategies include:
   - **Percentage rollout:** Enable the feature for a percentage of users _(e.g., 50%)_.
   -  **User targeting:** Enable the feature for specific users.
   - **Attribute-based targeting:** Enable the feature based on user attributes _(e.g., users with a "premium" subscription)_.
5. **Returning the Flag Value:** Based on the rule evaluation, the system returns the appropriate value for the flag (e.g., `true`, `false`, or a variant value like `"variantA"`).

## Supported type of flags
GO Feature Flag supports a variety of flag types, including:
- **Boolean**
- **String**
- **Integer**
- **Double**
- **Object**

For each flag type, the SDKs are providing specific APIs to be able to retrieve your flag in the right type inside your code.

## Example

Let's say you have a feature flag called `new_checkout_flow` with the following configuration:

```yaml title="flags.goff.yaml"
new_checkout_flow:
  variations:
    enabled: true
    disabled: false
  targeting:
    - query: user_segment eq "early_adopters"
      variation: enabled
  defaultRule:
    percentage:
      enabled: 20
      disabled: 80
```

If a user belongs to the `early_adopters` segment, the flag evaluation will return `true`.  
If a user does not belong to that segment, there's a **20% chance** the flag will return `true` due to the percentage rollout rule. Otherwise, the flag will return the `false`.

## Basic evaluation with GO Feature Flag

After setting up your flag configuration, you can evaluate the flag in your application code.
For this example *(in JS)*, we'll use the OpenFeature SDKs, with a GO Feature Flag provider:

```javascript
const evaluationContext = {
  targetingKey: "<my-key>",
   "user_segment": "early_adopters",
};
const defaultValue = false;

// get a boolean value
const boolValue = await client.getBooleanValue(
  'new_checkout_flow',
  defaultValue,
  evaluationContext);
```

As you can see, the evaluation context API takes 3 parameters _(this is true in most languages)_:
- The name of the flag to evaluate.
- A default value to return if the flag is not found or the evaluation fails. The evaluation API will always return a value, even if there is an error.
- An evaluation context giving information about the current user or request _([more information about evaluation context](evaluation-context.md))_.

You can also see that we are explicitly asking for a boolean value because `new_checkout_flow` is a boolean flag.

## Benefits of Dynamic Evaluation

Dynamic flag evaluation provides several advantages:
- **Instant control:** Change the state of features without deploying new code.
- **A/B testing:** Run experiments and gather data on different feature variations.
- **Gradual rollouts:** Release features to a small group of users before wider deployment.
- **Kill switches:** Quickly disable problematic features in production.

## How Evaluation is performed inside your provider?

Feature flag evaluation in GO Feature Flag depends on which type of SDK and provider you are using in your application.  
There are two main categories **Client Providers** and **Server Providers** (see [SDK paradigms](./sdk-paradigms.mdx))

The evaluation process is handled differently for each, below we will detail all the flows.

### Client Provider

When using a client SDK (e.g., JavaScript/React, Android, Swift), since you have a single evaluation context, GO Feature Flag will evaluate all flags once and you will use the local cache of evaluation.

<details>

```mermaid
sequenceDiagram
    box "Inside your application"
        participant app as Client<br/>Application
        participant sdk as OpenFeature<br/>SDK
        participant provider as GO Feature Flag<br/>provider
    end
    box GO Feature Flag
        participant goff as GO Feature Flag<br />Relay Proxy
    end

    note over app: SDK initialization
    app ->> sdk: Initialize OpenFeature + set Evaluation Context
    sdk ->> provider: Call provider init method
    provider ->> goff: Evaluate all flags
    goff ->> goff: Perform evaluation of all flags
    goff -->> provider: Evaluation responses
    provider -->> provider: Store evaluation responses in memory
    note over provider, goff: Bulk evaluation will be performed periodically <br/> if configuration change happens
    provider -->> sdk: Provider Ready
    sdk -->> app:

    note over app: 1st evaluation
    app ->> sdk: Evaluate flag "darkMode"<br/>with evaluation context
    sdk ->> provider: 
    provider ->> provider: Get evaluation response for "darkMode"
    provider -->> sdk: Evaluation response
    sdk -->> app:

    note over app: 2nd evaluation
    app ->> sdk: Evaluate flag "newOnboarding"<br/>with evaluation context
    sdk ->> provider: 
    provider ->> provider: Get evaluation response for "newOnboarding"
    provider -->> sdk: Evaluation response
    sdk -->> app:
```

</details>

### Server Provider: In Process Evaluation

- Your server-side provider fetches the flag configuration from the Relay Proxy once and caches it locally.
- Each evaluation is performed directly inside the provider — no per-evaluation network call to the Relay Proxy is needed.

<details>

```mermaid
sequenceDiagram
    box "Inside your application"
        participant app as Server<br/>Application
        participant sdk as OpenFeature<br/>SDK
        participant provider as GO Feature Flag<br/>provider
    end
    box GO Feature Flag
        participant goff as GO Feature Flag<br />Relay Proxy
    end

    note over app: SDK initialization
    app ->> sdk: Initialize OpenFeature
    sdk ->> provider: Call provider init method
    provider -->> goff: Retrieve flag configuration
    goff -->> provider: Flag configuration
    provider -->> provider: Store configuration in memory
    note over provider, goff: Configuration will be refreshed periodically<br/>if configuration change happens
    provider -->> sdk: Provider Ready
    sdk -->> app:

    note over app: 1st evaluation
    app ->> sdk: Evaluate flag "darkMode"<br/>with evaluation context
    sdk ->> provider: 
    provider ->> provider: Perform evaluation inside the provider
    provider -->> sdk: Evaluation response
    sdk -->> app:

    note over app: 2nd evaluation
    app ->> sdk: Evaluate flag "newOnboarding"<br/>with evaluation context
    sdk ->> provider: 
    provider ->> provider: Perform evaluation inside the provider
    provider -->> sdk: Evaluation response
    sdk -->> app: 
```

</details>


### Server Provider: Remote Evaluation

- Your server-side provider is configured to call the Relay Proxy for flag evaluations.
- This can simplify config management and centralize evaluations, but adds network round-trips on every evaluation.

<details>

```mermaid
sequenceDiagram
    box "Inside your application"
        participant app as Server<br/>Application
        participant sdk as OpenFeature<br/>SDK
        participant provider as GO Feature Flag<br/>provider
    end
    box GO Feature Flag
        participant goff as GO Feature Flag<br />Relay Proxy
    end

    note over app: SDK initialization
    app ->> sdk: Initialize OpenFeature
    sdk ->> provider: Call provider init method
    provider -->> provider: Provider init
    provider -->> sdk: Provider Ready
    sdk -->> app:

    note over app: 1st evaluation
    app ->> sdk: Evaluate flag "darkMode"<br/>with evaluation context
    sdk ->> provider: 
    provider ->> goff: Call evaluation API for "darkMode"<br/>with evaluation context
    goff -->> goff: Perform evaluation
    goff -->> provider: Evaluation response
    provider -->> sdk:
    sdk -->> app:

    note over app: 2nd evaluation
    app ->> sdk: Evaluate flag "newOnboarding"<br/>with evaluation context
    sdk ->> provider: 
    provider ->> goff: Call evaluation API for "newOnboarding"<br/>with evaluation context
    goff -->> goff: Perform evaluation
    goff -->> provider: Evaluation response
    provider -->> sdk: 
    sdk -->> app: 
```

</details>
