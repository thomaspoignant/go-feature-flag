# ⛳️ Flag Set

## Overview[​](#overview "Direct link to Overview")

A flag set is a collection of related flags. This grouping helps organize feature flags based on their intended use, facilitating easier management and deployment.

## About flag sets[​](#about-flag-sets "Direct link to About flag sets")

Flag sets are a powerful feature in GO Feature Flag that allows you to organize your feature flags into separate groups, each with its own configuration, API keys, `retrievers`, `exporters`, and `notifiers`.

This enables better organization and isolation of flags based on teams, environments, or applications.

### Key characteristics of flag sets:[​](#key-characteristics-of-flag-sets "Direct link to Key characteristics of flag sets:")

* 🔧 **Independent configurations**: Each flag set can have its own retrievers, exporters, and notifiers
* 🔑 **API key-based access**: Accessing to a flag set requires an API key, you can have multiple API keys for a flag set, we are using the API key to route the request to the appropriate flag set.
* 🏰 **Complete isolation**: There is no inheritance between flag sets - each is completely independent. A flag can only [depend on flags](https://gofeatureflag.org/docs/configure_flag/flag-dependencies.md) of the same flag set.

## Naming flag sets[​](#naming-flag-sets "Direct link to Naming flag sets")

The relay proxy reserves `default` for top-level configuration. Use a distinct name for each entry under `flagSets`. If a flag set uses [PostgreSQL](https://gofeatureflag.org/docs/integrations/store-flags-configuration/postgresql.md#filter-on-flagset), its name must be nonblank and match the `flagset` column. For other retrievers, the proxy generates a UUID when you omit the name.

## When to use flag sets ?[​](#when-to-use-flag-sets- "Direct link to When to use flag sets ?")

Flag sets are particularly useful in the following scenarios:

### 🏰 **Flags Isolation**[​](#-flags-isolation "Direct link to -flags-isolation")

When different teams need to manage their own flags independently.

* Frontend team manages UI-related feature flags
* Backend team manages API-related feature flags

Flag sets are particularly useful when you have different teams or applications that need to manage their own flags independently. Note that 2 teams can have identical flag name with different purposes without any collision if they are in different flag sets.

### 🖖 **Environment Separation**[​](#-environment-separation "Direct link to -environment-separation")

When you need separate flags for different environments:

* Development environment with experimental flags
* Staging environment with pre-production flags
* Production environment with stable flags

### 🏘️ **Multi-tenant Applications**[​](#️-multi-tenant-applications "Direct link to ️-multi-tenant-applications")

When serving multiple customers or organizations:

* Each customer has their own flag set
* Isolated flag configurations per customer
* Separate evaluation data tracking

info

If none of these scenarios apply to you, we recommend you to not use flag sets to keep it simple.

## How to access to a specific flag set ?[​](#how-to-access-to-a-specific-flag-set- "Direct link to How to access to a specific flag set ?")

To access a specific flag set, you need to include an API key in your evaluation requests. The relay proxy uses this API key to route your request to the appropriate flag set.

### **Using API Keys**[​](#using-api-keys "Direct link to using-api-keys")

When using flag sets, authentication is required for all evaluation requests.<br /><!-- -->To do so, you need to initialize your providers with the correct API key.

The API key is what we use to route the request to the appropriate flag set, so it is important to use the correct API key for the flag set you want to access.

### **How the routing works**[​](#how-the-routing-works "Direct link to how-the-routing-works")

1. **Extract API key**: The relay proxy extracts the API key from the `X-API-Key` or `Authorization` header
2. **Find flag set**: It looks up which flag set is associated with that API key
3. **Route request**: The evaluation request is routed to that specific flag set
4. **Return result**: The evaluation result comes from that flag set's flags

### **Flag change streams**[​](#flag-change-streams "Direct link to flag-change-streams")

The flag change streams (WebSocket and SSE) are scoped to the flag set of the API key: a connection only receives the changes of its own flag set, and the API key must be associated to a flag set. To watch several flag sets, open one connection per flag set. See [flag change streams](https://gofeatureflag.org/docs/relay-proxy/relay_proxy_endpoints.md#flag-change-streams) for the details.

## Managing flag sets at runtime[​](#managing-flag-sets-at-runtime "Direct link to Managing flag sets at runtime")

The relay proxy watches its configuration file and applies changes to flag sets **without a restart**:

* ➕ **Adding** a flag set: the new flag set is started immediately and becomes reachable as soon as the file change is detected.
* ➖ **Removing** a flag set: the flag set is stopped and its API keys stop being accepted.
* 🔑 **Changing the API keys** of an existing flag set: applied live.

warning

**Modifying** an existing flag set (its `retrievers`, `exporters`, `notifiers`, `pollingInterval`, …) is **not supported at runtime** — the only exception is its API keys. Any other modification is **ignored** and an error is logged; the change will only take effect the next time the relay proxy is **restarted** (because, on restart, the whole configuration file is loaded from scratch).

Runtime add/remove only works for flag sets that have an explicit, unique `name`. Flag sets with generated UUIDs cannot be managed at runtime.
