---
title: '🔗 Flag dependencies: make a feature flag depend on another one'
description: Put several flags under one parent to launch features together and manage large releases. See how dependsOn works, when it helps, and the trade-offs.
authors: [thomaspoignant]
tags: [feature flags, flag dependencies, release management, rollout]
image: ./banner.jpg
image_alt: 'A big gopher on top of a hill holds a flag switched ON, and three smaller gophers roped to it follow with their own flags'
category: Product
---

![Flag dependencies banner](./banner.jpg)

# Flag dependencies: make a feature flag depend on another one

Some features only make sense when another feature is already there.
An express payment button is useless for a user who still has the old checkout page.

Until now, you had two ways to handle this with GO Feature Flag: copy the targeting rules of the first flag into the second one, or check both flags in your code.
Both work, until someone updates one flag and forgets the other.

You can now write it in your flag configuration: **a flag can depend on another flag**.

<!--truncate-->

## Say it once, in the configuration

The new field is called `dependsOn`. The flag that has this field is the **child**, and the flag it points to is its **parent**.

```yaml title="flag-config.goff.yaml"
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
    variation: enabled
  # highlight-start
  dependsOn:
    - flag: new-checkout
      variation: enabled
  # highlight-end
```

You can read it like a sentence: `express-payment` depends on `new-checkout` being `enabled`.

| User           | `new-checkout` | `express-payment`                              |
|----------------|----------------|------------------------------------------------|
| Beta user      | `true`         | `true`                                         |
| Any other user | `false`        | Off, your application uses its default value   |

The targeting rule lives in one place. When you open the new checkout to more users, the express payment follows.

Your application does not change either. It evaluates `express-payment` like any other flag, and it never has to know that `new-checkout` exists.

## A simple flag hierarchy

With `dependsOn`, your flags are no longer a flat list. They form a small hierarchy with two roles, and each role answers its own question:

- **The parent** decides if something big is available to this user: a release, an area of your product, or a beta program.
- **The child** decides if this user gets one feature inside it. This question only matters when the parent serves the variation you expect.

![When the parent flag is on, each child follows its own rules. When the parent flag is off, all its children are off.](./parent-on-off.png)

There is no new type of flag to learn. A parent is a normal feature flag, with its own variations and rules, and you can still use it directly in your code.
A parent can have as many children as you need, and a child can have several parents.

## How it works

GO Feature Flag does three things when your application asks for a child flag:

1. It checks what each parent serves **to this same user**, with the rules of the parent.
2. It applies the rules of the child if every parent serves the variation you expect.
3. It turns the child off for this user if one parent does not match, and your application gets its default value.

![Your application asks for express-payment. Step 1: check if new-checkout serves enabled to this user. Step 2, if yes: apply the rules of express-payment. Step 3, if no: express-payment is off and your application uses its default value.](./evaluation-steps.png)

The child keeps its own targeting rules, percentages and schedule. The dependency is one more condition, checked first.

The `metadata` field in the evaluation result tells you which parent blocked the child and why.

```json
{
  "metadata": {
    "unmetDependsOnFlagName": "new-checkout",
    "unmetDependsOnReason": "variation not met"
  }
}
```

This is handy the day someone asks you _"why can't I see the express payment?"_.

## When is it useful?

### Synchronize the launch of several features

Two teams, two features, one announcement. Everything has to go live at the same time, and nobody wants to flip flags one by one during the keynote.
Add one flag for the release, and make the other flags depend on it.

```yaml title="flag-config.goff.yaml"
spring-release:
  variations:
    enabled: true
    disabled: false
  defaultRule:
    variation: disabled
  scheduledRollout:
    - date: 2027-03-01T09:00:00Z
      defaultRule:
        variation: enabled

new-navigation:
  variations:
    enabled: true
    disabled: false
  defaultRule:
    variation: enabled
  dependsOn:
    - flag: spring-release
      variation: enabled

new-dashboard:
  variations:
    enabled: true
    disabled: false
  defaultRule:
    percentage:
      enabled: 20
      disabled: 80
  dependsOn:
    - flag: spring-release
      variation: enabled
```

![Timeline of the launch. Before March 1st at 9:00 UTC, the three flags are off for everyone. After that, spring-release is enabled, new-navigation reaches 100% of the users and new-dashboard reaches 20% of the users.](./launch-timeline.png)

Nothing is visible before March 1st at 9:00 UTC. After that, everyone gets the new navigation and 20% of the users get the new dashboard.
Each team still controls its own flag, and the launch date is written once. If the date moves, you change one line.

### Manage a large release from one flag

A large release rarely goes from nobody to everybody in one step. With a parent flag, you move the whole release forward by editing **only the parent**.

For example, this version of `spring-release` opens the release to your own team and to 10% of your users:

```yaml title="flag-config.goff.yaml"
spring-release:
  variations:
    enabled: true
    disabled: false
  targeting:
    - name: our team
      query: email ew "@example.com"
      variation: enabled
  defaultRule:
    percentage:
      enabled: 10
      disabled: 90
```

The children don't change from the first test to the last user:

| Step              | What you change in `spring-release`     | Who can get the new features                        |
|-------------------|-----------------------------------------|-----------------------------------------------------|
| Test internally   | Target your own team                    | Your team, in production                            |
| Start the rollout | Serve `enabled` to 10% of the users     | Your team, and the same 10% for every feature       |
| Launch            | Serve `enabled` to everyone             | Everyone                                            |
| Step back         | Serve `disabled` to everyone            | Nobody, all the features go off together            |

Each child still applies its own rules on top. If only the new dashboard has a problem, turn off `new-dashboard` and keep the rest of the release online.

Once the release is stable, remove the `dependsOn` from the children, then delete the parent.

### Turn off a whole area during an incident

Your payment provider is down, and five features use it. You don't want to look for five flags at 3am.

Create a `payments` flag that is `enabled` for everyone, and add it as a parent of these five flags.
Switch `payments` to `disabled`, and the five features go off together. Switch it back, and each one returns to its own rules.

### Give several features to the same users

This one surprises a lot of people. A rollout of 10% on two flags does **not** select the same users twice, because each flag splits the users on its own.
You end up with some users who have the first feature, others who have the second one, and very few who have both.

![Two grids of 100 users. With 10% on each flag, about 1 user out of 100 gets both new-search and new-profile. With 10% on the parent, the same 10 users get both features.](./same-users.png)

Put the percentage on a parent when you want one consistent group:

```yaml title="flag-config.goff.yaml"
beta-program:
  variations:
    enabled: true
    disabled: false
  defaultRule:
    percentage:
      enabled: 10
      disabled: 90

new-search:
  variations:
    enabled: true
    disabled: false
  defaultRule:
    variation: enabled
  dependsOn:
    - flag: beta-program
      variation: enabled

new-profile:
  variations:
    enabled: true
    disabled: false
  defaultRule:
    variation: enabled
  dependsOn:
    - flag: beta-program
      variation: enabled
```

The same 10% of users get the new search and the new profile. Change the percentage of `beta-program`, and both features follow.

### Build on one version of a feature

A dependency works with any variation, so the parent can be more than an on/off flag.
Imagine you are testing two search engines, and the suggestions only work with the new one:

```yaml title="flag-config.goff.yaml"
search-engine:
  variations:
    classic: "v1"
    semantic: "v2"
  defaultRule:
    percentage:
      classic: 50
      semantic: 50

search-suggestions:
  variations:
    enabled: true
    disabled: false
  defaultRule:
    variation: enabled
  dependsOn:
    - flag: search-engine
      variation: semantic
```

Use the **name** of the variation (`semantic`) in `dependsOn`, and leave its value (`v2`) out of it.

## The trade-offs

We kept this first version simple on purpose. It comes with limits, and I prefer that you read them here than discover them in production.

### Only one level

A parent cannot have a parent. If `gift-card` depends on `express-payment`, then `express-payment` cannot depend on `new-checkout`.

![Not allowed: gift-card depends on express-payment, which already has new-checkout as a parent. Allowed: express-payment and gift-card both depend on new-checkout.](./one-level.png)

The benefit is that you can always understand a flag by looking at the flag and its direct parents.
The cost is that you have to keep your dependencies flat, usually by pointing all the children to the same top flag.

### All the parents must match

A child can have several parents, and **all of them** must serve the expected variation.
You cannot write _"this parent or that one"_, and you cannot accept two variations of the same parent.

### Off means the default value of your application

When a parent does not match, the child behaves like a disabled flag: your application gets the default value written in your code.
If this default value is `true`, turning off the parent turns the feature **on**.

Check your default values before you rely on a parent as an emergency switch. They should be what you want to serve when the feature is not available.

### Percentages combine

A child at 50% with a parent at 50% reaches about 25% of your users.
Leave the child at 100% if you want it to follow its parent exactly.

### Parents are harder to change

Other flags now rely on the parent, so be careful when you rename one of its variations, delete it, or add a `dependsOn` to it. Its children can stop being served.

Run the [linter](/docs/tooling/linter) in your CI to catch most of these mistakes before you deploy. It does not report a missing parent, because the parent can be in another file.
When you clean up your flags, remove the `dependsOn` from the children first, and delete the parent after.

This is also why I would not connect flags just because they belong to the same project. Add a dependency when the features need each other, or when you want to release them together.

## Update before you use it

Flag dependencies work with the relay proxy, the Go module and our OpenFeature providers.
Update these to their latest version before you add your first `dependsOn`:

- **The relay proxy**, or the Go module if you use it directly.
- **Your OpenFeature provider**, if it evaluates the flags inside your application.

:::warning
Do not skip this step. An older version does not know `dependsOn`: it ignores the field and serves the child **without checking its parents**.
:::

The [compatibility section](/docs/configure_flag/flag-dependencies#compatibility) of the documentation explains what to update for your setup.

## Try it

Look for two flags in your configuration that share the same targeting rules. This is probably your first dependency.

👉 **[Read the flag dependencies documentation](/docs/configure_flag/flag-dependencies)** to set it up.

If one of the trade-offs blocks you, for example if you need more than one level, please [open an issue](https://github.com/thomaspoignant/go-feature-flag/issues) and describe your use case. This is how we will decide what comes next.
