# Vendored Alpine CSP build

`alpine-csp-3.17.5.min.js` is the unmodified `package/dist/cdn.min.js` from the official npm `@alpinejs/csp@3.17.5` tarball:

- Source: `https://registry.npmjs.org/@alpinejs/csp/-/csp-3.17.5.tgz`
- npm tarball integrity: `sha512-7e5lYgzJJL2eZ7esnx+E7wtxws+VDs9em9ztttZ+AQAYEng2bABHFp2SUga0wt84RyfL7hc6B+S/RGglXsPf6w==`
- JavaScript SHA-256: `48c170c92032e527cbae71b8ce75cf1f96ca06fa869a6120ef0fe438d8e92c36`
- `ALPINE-LICENSE.md`: MIT license from Alpine's repository at the package's `gitHead`, `8d3d9a2f98385d4c879f4b5be080a0221279ed4d`.
- `VUE-LICENSE.txt`: MIT license for the bundled `@vue/shared` and `@vue/reactivity`, both `3.5.41`, extracted and compared from their official npm tarballs.

The browser loads this local asset; Go embeds it and does not need npm at runtime.
