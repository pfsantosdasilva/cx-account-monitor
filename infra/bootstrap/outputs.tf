output "deploy_role_arn" {
  value = aws_iam_role.deploy.arn
}

output "plan_role_arn" {
  value = aws_iam_role.plan.arn
}

# Every role of the app stack must set this as its permissions boundary.
output "permissions_boundary_arn" {
  value = aws_iam_policy.boundary.arn
}
