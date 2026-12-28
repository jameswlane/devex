/**
 * Centralized error handling utilities for consistent error management
 * across the application
 */

export class AppError extends Error {
	constructor(
		message: string,
		public code: string = "UNKNOWN_ERROR",
		public statusCode: number = 500,
		public context?: Record<string, unknown>,
	) {
		super(message);
		this.name = "AppError";
	}
}

export class NetworkError extends AppError {
	constructor(message: string, context?: Record<string, unknown>) {
		super(message, "NETWORK_ERROR", 503, context);
		this.name = "NetworkError";
	}
}

export class ValidationError extends AppError {
	constructor(message: string, context?: Record<string, unknown>) {
		super(message, "VALIDATION_ERROR", 400, context);
		this.name = "ValidationError";
	}
}

export class NotFoundError extends AppError {
	constructor(message: string, context?: Record<string, unknown>) {
		super(message, "NOT_FOUND_ERROR", 404, context);
		this.name = "NotFoundError";
	}
}

/**
 * Formats error messages for user display
 */
export function formatErrorMessage(error: unknown): string {
	if (error instanceof AppError) {
		return error.message;
	}

	if (error instanceof Error) {
		return error.message;
	}

	if (typeof error === "string") {
		return error;
	}

	return "An unexpected error occurred";
}

/**
 * Logs errors with context for debugging
 */
export function logError(
	error: unknown,
	context?: Record<string, unknown>,
): void {
	const errorInfo = {
		message: formatErrorMessage(error),
		stack: error instanceof Error ? error.stack : undefined,
		context,
		timestamp: new Date().toISOString(),
	};

	console.error("Application Error:", errorInfo);
}

/**
 * Enhanced retry mechanism with exponential backoff and jitter
 */
export async function withRetry<T>(
	operation: () => Promise<T>,
	options: {
		maxAttempts?: number;
		initialDelay?: number;
		maxDelay?: number;
		backoffFactor?: number;
		jitter?: boolean;
		shouldRetry?: (error: unknown, attempt: number) => boolean;
		abortSignal?: AbortSignal;
	} = {},
	context?: Record<string, unknown>,
): Promise<T> {
	const {
		maxAttempts = 3,
		initialDelay = 1000,
		maxDelay = 30000,
		backoffFactor = 2,
		jitter = true,
		shouldRetry = (error, _attempt) => {
			// Don't retry validation errors, not found errors, or abort signals
			if (error instanceof AppError) {
				return !["VALIDATION_ERROR", "NOT_FOUND_ERROR", "ABORTED"].includes(
					error.code,
				);
			}
			return true;
		},
		abortSignal,
	} = options;

	let lastError: unknown;

	for (let attempt = 1; attempt <= maxAttempts; attempt++) {
		try {
			// Check for cancellation
			if (abortSignal?.aborted) {
				throw new AppError(
					"Operation was cancelled",
					"OPERATION_CANCELLED",
					499,
				);
			}

			return await operation();
		} catch (error) {
			lastError = error;

			// Check if we should retry this error
			if (!shouldRetry(error, attempt) || attempt === maxAttempts) {
				logError(error, {
					...context,
					attempt,
					maxAttempts,
					finalAttempt: true,
				});
				throw error;
			}

			// Calculate delay with exponential backoff
			let delay = Math.min(
				initialDelay * backoffFactor ** (attempt - 1),
				maxDelay,
			);

			// Add jitter to prevent thundering herd
			if (jitter) {
				delay = delay * (0.5 + Math.random() * 0.5);
			}

			logError(error, {
				...context,
				attempt,
				maxAttempts,
				retryDelay: delay,
				willRetry: true,
			});

			// Wait before retry with abort signal support
			await new Promise((resolve, reject) => {
				const timeoutId = setTimeout(resolve, delay);

				if (abortSignal) {
					const onAbort = () => {
						clearTimeout(timeoutId);
						reject(new AppError("Retry cancelled", "RETRY_CANCELLED", 499));
					};

					if (abortSignal.aborted) {
						onAbort();
					} else {
						abortSignal.addEventListener("abort", onAbort, { once: true });
					}
				}
			});
		}
	}

	throw lastError;
}

/**
 * Error boundary helper for React components
 */
export interface ErrorBoundaryState {
	hasError: boolean;
	error?: Error;
	errorInfo?: React.ErrorInfo;
}

export function handleComponentError(
	error: Error,
	errorInfo: React.ErrorInfo,
): ErrorBoundaryState {
	logError(error, {
		componentStack: errorInfo.componentStack,
		errorBoundary: true,
	});

	return {
		hasError: true,
		error,
		errorInfo,
	};
}
