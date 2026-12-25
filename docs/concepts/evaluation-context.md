# 🔎 Evaluation Context

## Overview[​](#overview "Direct link to Overview")

All GO Feature Flag SDKs use an evaluation context to determine which variation of a feature flag to serve.

An evaluation context in a feature flagging system is crucial for determining the output of a feature flag evaluation.

It's a collection of pertinent data about the conditions under which the evaluation is being made. This data can be supplied through a mix of static information *(server name, IP, etc ...)* and dynamic inputs *(information about the user performing the action, etc ...)*, along with state information that is implicitly carried through the execution of the program.

## About contexts[​](#about-contexts "Direct link to About contexts")

GO Feature Flag evaluation contexts are data objects representing users, devices, organizations, and other entities that are used to determine which variation of a feature flag to serve.

The context is used to evaluate the [targeting queries](https://gofeatureflag.org/docs/configure_flag/target-with-flags.md) and determine which variation of a feature flag to serve to a user.

info

**Only the evaluation context attributes you provide are available for targeting queries.**

If you want to use a specific attribute in your targeting queries, you must include it in the evaluation context. If not present the query will not apply.

## Example context: Mike Wazowski at Monsters, Inc.[​](#example-context-mike-wazowski-at-monsters-inc "Direct link to Example context: Mike Wazowski at Monsters, Inc.")

As an example, let's assume Mike Wazowski is one of your end users. He is a scare assistant who works on the scare floor at Monsters, Inc with James P. Sullivan.<br /><!-- -->Mike has two mobile devices, an Android phone and an iPad tablet. Mike uses your application on both devices as part of his work.

Given this information, you may know the following things about Mike Wazowski:

* his name, email and job title *("Scare assistant")*
* his employee ID *(used for the targetingKey)*
* his work station position *("scare floor")*
* his organization's name *("Monsters, Inc."),*
* his device's type *("iPad")*
* his coworker's name *("James P. Sullivan")*

Here is an example of what the data structure for Mike Wazowski evaluation context object might look like:

evaluation context

```
{

  "targetingKey": "34c7f8ab-6d14-4aa6-a77f-effc6245da6f",

  "firstname": "Mike",

  "lastname": "Wazowski",

  "email": "mike.wazowski@monster.inc",

  "organization": "Monsters, Inc.",

  "jobFunction": "Scare assistant",

  "location": "scare floor",

  "coworker": "James P. Sullivan",

  "device": "iPad"

}
```

## Targeting Key[​](#targeting-key "Direct link to Targeting Key")

info

**The targeting key requirement depends on the flag and provider.**

Percentage and progressive rollouts require a non-empty key for bucketing. This includes rules introduced by scheduled rollout steps. By default, the `targetingKey` supplies this value; a configured [custom bucketing key](https://gofeatureflag.org/docs/configure_flag/custom-bucketing.md) can supply it instead.

Static flags and attribute-based targeting without bucketing can be evaluated without a targeting key.

A **targeting key** is a unique identifier that represents the context of the evaluation *(email, session id, a fingerprint or anything that is consistent)*, ensuring that they are consistently exposed to the same variation of a feature, even across multiple visits or sessions.

The targeting key is used to ensure that a user consistently receives the same variation of a feature flag over time.<br /><!-- -->For instance, **GO Feature Flag** ensures that in cases where a feature is being rolled out to a percentage of users, based on the targeting key, they will see the same variation each time they encounter the feature flag.

## Reserved properties in the evaluation context[​](#reserved-properties-in-the-evaluation-context "Direct link to Reserved properties in the evaluation context")

danger

The `gofeatureflag` key is reserved. Only set the properties listed below, any other usage may break internal features of GO Feature Flag.

**Do not use `gofeatureflag` or any of its properties in your targeting queries.**<br /><!-- -->They are internal to GO Feature Flag and may be absent depending on the provider and the evaluation mode *(remote or in-process)*, so the same rule could return different results.<br /><!-- -->If you need to target on one of these values, add it to the evaluation context under your own key.

You can set these properties to change how GO Feature Flag behaves:

| Field                            | Description                                                                                                                                                                                                                                                                                 |
| -------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `gofeatureflag.currentDateTime`  | If this property is set, we will use this date as base for all the rollout strategies which implies dates *(experimentation, progressive and scheduled)*.<br />**Format:** Date following the RFC3339 format.                                                                               |
| `gofeatureflag.flagList`         | If this property is set, in the bulk evaluation mode (for the client SDK) we will only evaluate the flags in this list.<br />If empty or not set the default behavior is to evaluate all the flags.<br />**Format:** \[]string                                                              |
| `gofeatureflag.exporterMetadata` | Metadata added to the feature events sent to the exporter when the flag is evaluated by the relay proxy or the GO module.<br />OpenFeature providers may set it automatically, use the exporter metadata option of your provider instead.<br />**Format:** map\[string]string\|number\|bool |
