"""Combine a base and a variant, check the result and print the blueprint."""

from omegaconf import OmegaConf

from reploy_blueprint_schema import Blueprint

BASE = """
image: debian:13
blueprint_file:
  blueprint:
    schema: 1
    version: 0.1.0
    compatibility:
      platforms: [linux/amd64]
  environment:
    id: example
    base:
      image: ${image}
    install:
      success:
        lines: ["installed in {{ reploy.scope }} scope"]
"""
VARIANT = """
blueprint_file:
  environment:
    id: example-variant
"""


def build() -> str:
    config = OmegaConf.merge(OmegaConf.create(BASE), OmegaConf.create(VARIANT))
    # resolve=True replaces ${...}. It keeps {{ ... }}, which belongs to Reploy.
    authored = OmegaConf.to_container(config.blueprint_file, resolve=True)
    # This checks names and types. Do not write its result: it has a null for
    # every field that you left out.
    OmegaConf.merge(OmegaConf.structured(Blueprint), authored)
    return OmegaConf.to_yaml(config.blueprint_file, resolve=True)


if __name__ == "__main__":
    print(build(), end="")
