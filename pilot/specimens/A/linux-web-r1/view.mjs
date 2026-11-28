export function mountCounter(increment) {
  const display = document.querySelector('output');
  const button = document.querySelector('button');
  let count = Number(display.textContent);

  button.addEventListener('click', () => {
    display.textContent = String(count);
    count = increment(count);
  });
}
