# Cave preview notes

Use relative paths for scripts, stylesheets, and uploaded images. For `<img>` and CSS backgrounds, use an uploaded image path or a direct HTTPS image URL. If the user supplied a direct HTTPS image URL, use it as-is: the browser loads it, and Cave does not download a copy. If there is no direct image URL, ask for one or suggest uploading. Data URLs are blocked. CSS gradients can make a star field without images. Saving files does not confirm they rendered.
