export function projectSignInURL(hash = window.location.hash) {
  if (!hash) return '/auth/login'
  return '/auth/login?' + new URLSearchParams({ returnTo: hash })
}
