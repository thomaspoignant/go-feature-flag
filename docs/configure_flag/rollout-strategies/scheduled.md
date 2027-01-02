# ⏱️ Scheduled rollout

## Overview[​](#overview "Direct link to Overview")

Scheduled rollout offer a structured, multi-stage approach to flag deployment, automating the rollout to specific environments and audiences.

At each stage happening on a specific date, you can modify your feature flags as you want, allowing to change the target audience of your flag.<br /><!-- -->While this sounds deceptively straightforward, it unlocks the potential for users to create complex release strategies by scheduling the incremental steps in advance.

*For example, you may want to turn a feature ON for internal testing tomorrow and then enable it for your ‘beta’ user segment four days later.*

## Define a scheduled rollout[​](#define-a-scheduled-rollout "Direct link to Define a scheduled rollout")

To use a scheduled rollout, you need to set the `scheduledRollout` field in your flag configuration.

This field is an array of **steps**, each step is a map with a `date` field and the other fields are the fields you want to update in your flag.

## Format[​](#format "Direct link to Format")

info

You can change most of the fields of your flag, see [the fields a step cannot change](#fields-a-step-cannot-change). Since your configuration has not been changed manually, it does not trigger any notifier.

| Field       | Description                                                                                                                                                                                                                                                                                                                                                                                   |
| ----------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| **`steps`** | The only mandatory field in a **step** is the `date`.<br />**If no date is provided the step will be skipped.**<br /><br />The other attributes of your `step` are what you want to update your flag, so most of the fields available in the flag format can be updated *([see the exceptions](#fields-a-step-cannot-change))*.<br />The new value in a field will override the existing one. |

### Fields a step cannot change[​](#fields-a-step-cannot-change "Direct link to Fields a step cannot change")

Define [`dependsOn`](https://gofeatureflag.org/docs/configure_flag/flag-dependencies.md) at the root of the flag. A step that contains `dependsOn` makes the flag invalid and prevents it from loading. To enable a child flag on a specific date, [schedule the change on the parent](https://gofeatureflag.org/docs/configure_flag/flag-dependencies.md#scheduled-steps-cannot-change-the-dependencies).

Steps ignore `bucketingKey`, `metadata` and nested `scheduledRollout` fields. Define those fields at the root of the flag.

## Example[​](#example "Direct link to Example")

In this example, the flag will be update multiple times:

1. We will add a targeting rule to target beta users at `2020-04-10T00:00:00.1+02:00`.
2. We will update the query of this rule later to target non-beta users at `2022-05-12T15:36:00.1+02:00`.

```
scheduled-flag:

  variations:

    variationA: A

    variationB: B

  defaultRule:

    name: defaultRule

    percentage:

      variationA: 100

      variationB: 0

  scheduledRollout:

    - date: 2020-04-10T00:00:00.1+02:00

      targeting:

        - name: rule1

          query: beta eq "true"

          percentage:

            variationA: 0

            variationB: 100



    - date: 2022-05-12T15:36:00.1+02:00

      targeting:

        - name: rule1

          query: beta eq "false"
```
