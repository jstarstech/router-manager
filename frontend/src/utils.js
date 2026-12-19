/**
 * Format a duration string (e.g. "1w2d3h4m5s") into a human-readable format (e.g. "1d 03:04:05")
 * @param {string} duration - The duration string to format
 * @returns {string} - The formatted duration string
 */
export function formatDurationToDaysTime(duration) {
  const multipliers = {
    w: 7 * 24 * 3600,
    d: 24 * 3600,
    h: 3600,
    m: 60,
    s: 1,
  };

  // 1. Extract numbers and units using regex
  const regex = /(\d+)([wdhms])/g;
  let totalSeconds = 0;
  let match;

  while ((match = regex.exec(duration)) !== null) {
    totalSeconds += parseInt(match[1]) * multipliers[match[2]];
  }

  // 2. Calculate days and remaining parts
  const days = Math.floor(totalSeconds / (24 * 3600));
  const remainingSeconds = totalSeconds % (24 * 3600);

  const hours = Math.floor(remainingSeconds / 3600);
  const minutes = Math.floor((remainingSeconds % 3600) / 60);
  const seconds = remainingSeconds % 60;

  // 3. Format as "Xd HH:mm:ss"
  const pad = (num) => String(num).padStart(2, "0");
  return `${days}d ${pad(hours)}:${pad(minutes)}:${pad(seconds)}`;
}

export function isHealthConnected(response) {
  return response?.connected === true;
}
