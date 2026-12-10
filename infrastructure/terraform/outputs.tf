output "dynamodb_table_arn" {
  description = "ARN of the DynamoDB table"
  value       = aws_dynamodb_table.dynamodb_table.arn
}

output "dynamodb_table_name" {
  description = "Name of the DynamoDB table"
  value       = aws_dynamodb_table.dynamodb_table.name
}

output "cognito_user_pool_id" {
  value       = local.enable_cognito_auth ? aws_cognito_user_pool.satang[0].id : null
  description = "Cognito user pool ID; null when deploying to local emulation."
}

output "cognito_app_client_id" {
  value       = local.enable_cognito_auth ? aws_cognito_user_pool_client.satang[0].id : null
  description = "Cognito app client ID; null when deploying to local emulation."
}

output "api_gateway_jwt_issuer" {
  value       = local.enable_cognito_auth ? aws_apigatewayv2_authorizer.cognito[0].jwt_configuration[0].issuer : null
  description = "JWT issuer configured for the API Gateway authorizer."
}
