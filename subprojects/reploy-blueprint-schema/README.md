# Reploy blueprint schema

Typed Python classes for the [Reploy](https://github.com/omry/reploy) blueprint
format. They find wrong names and types early in a blueprint that you write as
plain data, for example with OmegaConf or Hydra.

This package is incubated in the Reploy repository. It is not published yet, and
its interface can still change. It describes the blueprint format of the Reploy
version in the same checkout.

## Use it with OmegaConf

See [`examples/omegaconf_usage.py`](examples/omegaconf_usage.py):

```python
authored = OmegaConf.to_container(config.blueprint_file, resolve=True)
OmegaConf.merge(OmegaConf.structured(Blueprint), authored)  # check names and types
text = OmegaConf.to_yaml(config.blueprint_file, resolve=True)
```

Then check the text with Reploy itself:

```bash
reploy validate ./example.blueprint.yaml
```

## What is checked where

The classes check names and types only. `reploy validate` is the authority. It
checks values, combinations, platforms and expressions.

- **Write your own data, not the checked copy or a `Blueprint` object.** They have
  a null for every field that you left out, and Reploy rejects some of them. `None`
  in a class means "not set here". It is not Reploy's default.
- **Quote text that looks like a boolean or a number.** OmegaConf reads YAML 1.1
  and changes the plain form before this check, and Reploy can then accept the
  changed value. For example `yes` becomes `true`, `version: 1.10` becomes `1.1`,
  and `010` in `argv` becomes `8`. Write `"yes"`, `"1.10"` and `"010"`. This matters
  most when you load a blueprint that was written by hand.
- **OmegaConf writes some text without quotes that Reploy reads as a number or a
  date**, such as `"0o17"` and `"2020-1-1"`. This matters only where a blueprint
  accepts any value, as in `vars`.
- **Some values can look right here and fail in Reploy.** OmegaConf changes `"5"`
  to a number in the checked copy. Your own data keeps the text, and Reploy rejects
  it where it needs a number.
- **`${...}` belongs to OmegaConf and `{{ ... }}` belongs to Reploy.** Write
  `\${...}` for a literal dollar expression. Use `resolve=True` as shown above.
  `OmegaConf.resolve` removes the backslash, and the text becomes a reference again.
- **Fields of type `Any` accept several forms.** The comment next to each one
  names them. Only Reploy checks what is inside.

The classes need no other package. OmegaConf is only needed to run the check.

## Develop

Change these classes in the same pull request as Reploy's blueprint format. The
tests compare them with a real `reploy` command. Run them on Linux x86_64 with
Python 3.14:

```bash
nox -s blueprint-schema
```
